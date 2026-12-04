.PHONY: run build test race vet fmt check cross-build
run:
	go run ./cmd/relay -config configs/relay.local.yaml
build:
	mkdir -p bin
	go build -trimpath -o bin/relay ./cmd/relay
test:
	go test ./... -count=1 -timeout=120s
race:
	go test -race ./... -count=1 -timeout=180s
vet:
	go vet ./...
fmt:
	gofmt -w cmd internal tests
check:
	go vet ./...
	go test ./... -count=1 -timeout=120s
cross-build:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/relay-linux-amd64 ./cmd/relay
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o bin/relay-windows-amd64.exe ./cmd/relay
