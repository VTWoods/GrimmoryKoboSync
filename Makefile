APP_NAME := grimmory-sync
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w -X main.version=$(VERSION)

.PHONY: test build build-kobo package clean

test:
	go test -v -race ./...

build:
	go build -ldflags="$(LDFLAGS)" -o bin/$(APP_NAME) ./cmd/grimmory-sync

build-kobo:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -ldflags="$(LDFLAGS)" -o bin/$(APP_NAME)-armv7 ./cmd/grimmory-sync

package: build-kobo
	rm -rf dist/stage dist/GrimmoryKoboSync-$(VERSION)-kobo.zip
	mkdir -p dist/stage/.adds/grimmory-sync dist/stage/.adds/nm
	cp bin/$(APP_NAME)-armv7 dist/stage/.adds/grimmory-sync/$(APP_NAME)
	chmod +x dist/stage/.adds/grimmory-sync/$(APP_NAME)
	cp packaging/config.example.yaml dist/stage/.adds/grimmory-sync/config.example.yaml
	cp packaging/nm/grimmory dist/stage/.adds/nm/grimmory
	cd dist/stage && zip -r ../GrimmoryKoboSync-$(VERSION)-kobo.zip .adds

clean:
	rm -rf bin dist
