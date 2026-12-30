package mp4

import (
	"bytes"
	"reflect"
	"sync"
	"testing"
)

func TestFusionLazyFields(t *testing.T) {
	// Use a fresh definition so test order cannot hide eager initialization.
	def := &boxDef{dataType: reflect.TypeOf(Ftyp{})}
	if def.fields != nil {
		t.Fatal("unexpected precomputed fields")
	}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fields := def.getFields()
			if len(fields) != 3 || &fields[0] != &def.getFields()[0] {
				t.Error("fields are not shared")
			}
			box := &Ftyp{MajorBrand: [4]byte{'i', 's', 'o', 'm'}, MinorVersion: 512}
			var b bytes.Buffer
			if _, err := Marshal(&b, box, Context{}); err != nil {
				t.Error(err)
				return
			}
			if !bytes.Equal(b.Bytes(), []byte{'i', 's', 'o', 'm', 0, 0, 2, 0}) {
				t.Error("unexpected ftyp payload")
			}
			var got Ftyp
			if _, err := Unmarshal(bytes.NewReader(b.Bytes()), uint64(b.Len()), &got, Context{}); err != nil {
				t.Error(err)
				return
			}
			if got.MajorBrand != box.MajorBrand || got.MinorVersion != box.MinorVersion {
				t.Error("ftyp mismatch")
			}
			if _, err := Stringify(&got, Context{}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}
