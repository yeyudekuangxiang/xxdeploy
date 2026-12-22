# 版本号与发布工作流一致：标签 v0.5.0 对应版本 0.5.0
VERSION ?= $(patsubst v%,%,$(shell git describe --tags --always 2>/dev/null || echo 0.5.0))
LDFLAGS := -s -w -X main.version=$(VERSION)
WAILS ?= wails3

.PHONY: all web build test e2e dist desktop desktop-universal desktop-windows clean

# 浏览器版：构建前端并打包为单个可执行文件 bin/xxdeploy
all: web build

web:
	cd web && npm install --no-audit --no-fund && npm run build

build:
	go build -ldflags "$(LDFLAGS)" -o bin/xxdeploy .

test:
	go vet ./...
	go test -race ./...
	cd web && npm run typecheck

# 端到端测试：需要本机 Docker
e2e:
	./scripts/e2e/run.sh

# 浏览器版交叉编译（与发布工作流相同的 5 个平台）
dist: web
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/xxdeploy-windows-amd64.exe .
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/xxdeploy-linux-amd64 .
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/xxdeploy-linux-arm64 .
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/xxdeploy-darwin-arm64 .
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/xxdeploy-darwin-amd64 .

# 桌面版（Wails v3，需要 wails3 CLI：go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0）
# 产物在 build/bin/：macOS 为 xxdeploy.app，Windows 为 xxdeploy.exe 与安装程序
desktop:
	$(WAILS) task package VERSION=$(VERSION)

desktop-universal:
	$(WAILS) task darwin:package:universal VERSION=$(VERSION)

desktop-windows:
	$(WAILS) task windows:build VERSION=$(VERSION)

clean:
	rm -rf bin dist build/bin
