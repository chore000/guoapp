# 红果签名服务兜底（openhongguo-signer）

内置签名是按抓包移植的，服务端一换档位就要等我们改代码发版。这个容器跑的是 App 自带的
`libmetasec_ml.so`（unidbg），换档时只要更新镜像，客户端不用动。

## 启动

```sh
cd deploy/hongguo-signer
cp .env.example .env   # 需要鉴权时改 SIGNER_TOKEN
docker compose up -d
curl -s http://127.0.0.1:19830/ready
```

首次启动要 10–20 秒，`/ready` 返回 `{"service":"openhongguo-signer","ready":true}` 才算就绪。

## 让客户端用它

三个环境变量，不配就完全走内置签名：

| 变量 | 说明 |
|---|---|
| `ZGJ_HONGGUO_SIGNER_URL` | 例如 `http://127.0.0.1:19830`，留空即关闭 |
| `ZGJ_HONGGUO_SIGNER_TOKEN` | 容器设了 `SIGNER_TOKEN` 时必填，走 `X-Signer-Token` 头 |
| `ZGJ_HONGGUO_SIGNER_ALWAYS` | `1` = 不先用内置签名，所有请求直接交给签名服务 |

默认策略是**兜底**：先用内置签名，只有当服务端回空包（HTTP 200 + 0 字节）时才用签名服务重签一次，
同一次调用最多多发一个请求。成功会在诊断日志里留一条 `hongguo_signer_fallback`。

## 自检

```sh
cd native/core
HG_SIGNER=1 go test -run TestProbeSigner -v -count=1
```

## 注意

- 能访问这个端口的人都能签任意请求，对外暴露必须设 `SIGNER_TOKEN`。
- 镜像 tag 与 SDK 版本对齐（例如 `v0.4.1` 对应 SDK 0.4.1）。服务端换档时更新 tag 即可。
