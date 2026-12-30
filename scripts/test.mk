ifeq ($(shell getconf LONG_BIT),64)
  RACE=-race
endif

test-internal:
	go generate $(GENERATE_FLAGS) ./...
	# Nested replace modules are not covered by ./...
	go test $(RACE) github.com/bluenviron/gohlslib/v2 github.com/bluenviron/gohlslib/v2/pkg/storage github.com/datarhei/gosrt github.com/pion/interceptor/internal/rtpbuffer
	go test $(RACE) github.com/bluenviron/mediacommon/v2/pkg/codecs/h264 github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts github.com/abema/go-mp4 github.com/bluenviron/gortsplib/v5 github.com/bluenviron/gortsplib/v5/pkg/ringbuffer github.com/bluenviron/gortsplib/v5/pkg/rtpsender github.com/bluenviron/gortsplib/v5/pkg/format/rtph264 github.com/bluenviron/gortsplib/v5/pkg/format/rtph265 github.com/bluenviron/gortmplib/pkg/message
	go test -v $(RACE) -coverprofile=coverage-internal.txt \
	$$(go list ./internal/... | grep -v /core)

test-core:
	go test -v $(RACE) -coverprofile=coverage-core.txt ./internal/core

test: test-internal test-core

define DOCKERFILE_TEST_32
ARG ARCH
FROM $$ARCH/$(BASE_IMAGE)
RUN apk add --no-cache make gcc musl-dev
WORKDIR /s
COPY go.mod go.sum ./
COPY third_party/ ./third_party/
RUN go mod download
endef
export DOCKERFILE_TEST_32

test-32:
	go generate ./internal/dashboard
	echo "$$DOCKERFILE_TEST_32" | docker build -q . -f - -t temp --build-arg ARCH=i386
	docker run --rm \
	-v "$(shell pwd):/s" \
	temp \
	make test GENERATE_FLAGS="-skip npm"
