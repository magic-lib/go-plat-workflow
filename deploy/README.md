# 部署流程服务

流程服务和截图服务（[workflow/flowshot](../workflow/flowshot/README.md)）用 docker compose 一起启动、一起更新。
两边互相访问的地址已写在 `docker-compose.yml` 里，截图服务不用单独配置，也不对外开放端口。

需要 Docker Compose 2.x。服务器上只要有 `docker-compose.yml`、`.env`、`app.yaml` 三个文件，放在同一目录。

## 第一次部署

1. `cp .env.example .env`，填镜像仓库地址和标签（`test`、`master` 或 tag）。
2. 把流程服务现在用的配置文件放到同目录，命名为 `app.yaml`（没有就从 `workflow/etc/app.yaml.demo` 复制后修改）。
   容器以 uid 10001 运行，要能读到这个文件。数据库地址不能写 `127.0.0.1`，那是容器自己。
3. 现在的容器如果还设置了其它环境变量，写进 `.env`。
4. 停掉并删除现在的流程服务容器（会短暂中断，否则端口冲突），再启动：

   ```bash
   docker compose up -d
   ```

## 更新

改用新 tag 时先改 `.env` 里的 `WORKFLOW_TAG`，然后：

```bash
docker compose pull && docker compose up -d
```

镜像没变的容器不会重启。要先等 GitLab 流水线的 `build` 和 `build-flowshot` 都完成，两个镜像才都有新标签。

## 检查

```bash
docker compose ps
```

`workflow` 和 `flowshot` 都应为 running。调用 `/api/flow-view/image` 返回的图与页面一致即正常；
如果是 Graphviz 图，看 `docker compose logs workflow` 里的 `flow-view page capture failed`。
