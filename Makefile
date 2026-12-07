.PHONY: test build install

test:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "gofmt needed" && exit 1)
	go vet ./...
	go test -race ./...

build:
	go build -o gh-watch .

install: build
	gh extension remove watch 2>/dev/null || true
	gh extension install .
