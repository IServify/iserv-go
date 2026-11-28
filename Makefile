.PHONY: all fmt vet test test-race bench fuzz lint vuln clean

all: vet test

fmt:
	gofmt -s -w .

vet:
	go vet ./...

test:
	go test -shuffle=on -count=1 -cover ./...

test-race:
	go test -race -shuffle=on -count=1 -coverprofile=coverage.out ./...

bench:
	go test -run='^NONE$$' -bench=. -benchmem -count=5 ./...

fuzz:
	go test -fuzz=FuzzParseICalEvents -fuzztime=15s ./internal/dav
	go test -fuzz=FuzzParseVCardContacts -fuzztime=15s ./internal/dav

lint:
	golangci-lint run ./...

vuln:
	govulncheck ./...

clean:
	rm -f coverage.out coverage.html
