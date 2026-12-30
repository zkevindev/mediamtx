package conf

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/bluenviron/mediamtx/internal/conf/jsonwrapper"
)

const durationDay = 24 * time.Hour

func parseDuration(in string) (time.Duration, error) {
	switch in {
	case "", "0", "+0", "-0":
		return 0, nil
	}

	rest, sign := in, ""
	if len(rest) > 1 && (rest[0] == '+' || rest[0] == '-') {
		sign, rest = rest[:1], rest[1:]
	}

	var total time.Duration
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i > 0 && i < len(rest) && rest[i] == 'd' {
		days, err := strconv.ParseUint(rest[:i], 10, 64)
		if err != nil || days > math.MaxInt64/uint64(durationDay) {
			return 0, fmt.Errorf("invalid duration %q", in)
		}

		total = time.Duration(days) * durationDay
		if sign == "-" {
			total = -total
		}
		rest = rest[i+1:]
	}

	for rest != "" {
		n := 0
		for n < len(rest) && ((rest[n] >= '0' && rest[n] <= '9') || rest[n] == '.') {
			n++
		}
		u := n
		for u < len(rest) && (rest[u] < '0' || rest[u] > '9') && rest[u] != '.' {
			u++
		}
		if n == 0 || u == n {
			return 0, fmt.Errorf("invalid duration %q", in)
		}
		part := rest[:u]

		value, err := time.ParseDuration(sign + part)
		if err != nil || (value > 0 && total > math.MaxInt64-value) ||
			(value < 0 && total < math.MinInt64-value) {
			return 0, fmt.Errorf("invalid duration %q", in)
		}

		total += value
		rest = rest[len(part):]
	}

	return total, nil
}

// Duration is a duration. It differs from the standard duration in these ways:
// - it is unmarshaled/marshaled from/to a string (instead of a number)
// - it supports days
type Duration time.Duration

func (d Duration) marshalInternal() string {
	days := time.Duration(d) / durationDay
	nonDays := time.Duration(d) % durationDay
	ret := ""
	if d < 0 {
		ret = "-"
		days = -days
		nonDays = -nonDays
	}

	if days > 0 {
		ret += strconv.FormatInt(int64(days), 10) + "d"
	}

	if nonDays != 0 {
		ret += nonDays.String()
	}

	return ret
}

// MarshalJSON implements json.Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.marshalInternal())
}

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var in string
	if err := jsonwrapper.Unmarshal(b, &in); err != nil {
		return err
	}

	value, err := parseDuration(in)
	if err != nil {
		return err
	}
	*d = Duration(value)
	return nil
}

// UnmarshalEnv implements env.Unmarshaler.
func (d *Duration) UnmarshalEnv(_ string, v string) error {
	return d.UnmarshalJSON([]byte(`"` + v + `"`))
}
