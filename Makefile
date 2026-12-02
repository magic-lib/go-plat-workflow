# 构建时把 magic-lib 内部库更新到 master 最新。
# GOPROXY 对 @master 的解析有缓存，刚合并的新版本可能还解析到旧提交，go get 会把 go.mod 里更新的版本降级
# （曾导致 CI 编译报 undefined）；因此发现降级时恢复为 go.mod 原来的版本，只允许升级。
MAGIC_LIBS := go-plat-trace go-plat-cache go-plat-curl go-plat-mysql go-plat-mq go-plat-retry go-plat-startupcfg go-plat-utils

gen-update-package:
	@for lib in $(MAGIC_LIBS); do \
		mod=github.com/magic-lib/$$lib; \
		before=$$(go list -m -f '{{.Version}}' $$mod 2>/dev/null); \
		echo "go get $$mod@master"; \
		out=$$(go get $$mod@master 2>&1); rc=$$?; \
		[ -n "$$out" ] && echo "$$out"; \
		[ $$rc -eq 0 ] || exit $$rc; \
		if [ -n "$$before" ] && echo "$$out" | grep -q "downgraded $$mod "; then \
			echo "keep $$mod@$$before: proxy @master is older than go.mod"; \
			go get $$mod@$$before || exit 1; \
		fi; \
	done
	go mod tidy

build:
	go build -o /Volumes/MacintoshData/workspace/goland-framework/code/magic-lib/web/workflow ./workflow/web/cmd/
	/Volumes/MacintoshData/workspace/goland-framework/code/magic-lib/web/workflow

run:
	go run ./workflow/web/cmd/