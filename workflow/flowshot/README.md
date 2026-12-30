# 流程执行路径截图服务

把流程服务的 `/flow-view` 页面截成 PNG，供 `/api/flow-view/image` 返回给业务后台留存。
页面由流程服务提供，改页面不用更新本服务；只有改了本目录或要升级 Chromium 时，才需要用新镜像重新启动。

## 调用关系

```
业务后台 → 流程服务 /api/flow-view/image?share=&trace_id=&sub_chain_id=
        → 截图服务 /shot（同样的参数）→ 打开流程服务 /flow-view 页面 → 返回 PNG
```

没有部署截图服务，或截图失败时，流程服务改用 Graphviz 画图返回。业务后台的调用超时建议 90 秒以上。

## 部署

推荐用 [deploy/](../../deploy/README.md) 里的 docker compose 与流程服务一起启动，不用下面的步骤。单独部署时：

1. 镜像：test、master 和 tag 的 GitLab 流水线自动构建，标签与主镜像相同，即 `<镜像仓库>/flowshot:<test、master 或 tag>`。
2. 启动，只放在内网，不要对外开放端口；内存至少留 1.5GB（同时截 2 张图时峰值约 1GB）：

   ```bash
   docker run -d --name flowshot --restart always -m 1500m --network <流程服务所在网络> \
     -e FLOW_VIEW_BASE_URL=http://<流程服务内网地址>:8686 <镜像仓库>/flowshot:<标签>
   ```

3. 流程服务增加环境变量 `WF_FLOW_SHOT_URL=http://flowshot:8687` 后重启。

| 环境变量 | 说明 |
|---|---|
| `FLOW_VIEW_BASE_URL` | 流程服务的内网地址，必填；只会打开这个地址的页面 |
| `LISTEN_ADDR` | 监听地址，默认 `:8687` |
| `TZ` | 图片上执行时间的时区，默认 `Africa/Lusaka` |

健康检查：`GET /health`。
