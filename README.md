# caddy-naive-uot

NaiveProxy 服务端（Caddy + [`klzgrad/forwardproxy@naive`](https://github.com/klzgrad/forwardproxy/tree/naive)），外加对 sing-box **UDP over TCP（UoT）** 的支持。

原版 naive 服务端只能转发 TCP。sing-box 的 naive 出站开启 `udp_over_tcp` 后，会向代理请求一个魔法域名（`sp.v2.udp-over-tcp.arpa` 或 `sp.udp-over-tcp.arpa`）的隧道，再把 UDP 包装在里面发送。原版服务端不认识这个域名，所以 UDP 不通。本仓库的补丁让服务端识别它并转发 UDP。

这里只存补丁和构建流程，不是上游的 fork。每次构建都现拉上游的最新代码再套补丁。

## 下载

构建产物在 [Releases](https://github.com/nyacat/caddy-naive-uot/releases/latest)，是静态链接的 Linux 二进制：

```bash
curl -fsSLO https://github.com/nyacat/caddy-naive-uot/releases/latest/download/caddy-linux-amd64
curl -fsSLO https://github.com/nyacat/caddy-naive-uot/releases/latest/download/sha256sums.txt
sha256sum --check --ignore-missing sha256sums.txt
chmod +x caddy-linux-amd64
./caddy-linux-amd64 list-modules | grep forward_proxy
```

arm64 机器把文件名换成 `caddy-linux-arm64`。

## 用法

服务端的 Caddyfile 和原版 naive 完全一样，UoT 不需要任何额外配置：

```
{
	order forward_proxy first
}

:443, example.com {
	forward_proxy {
		basic_auth 用户名 密码
		hide_ip
		hide_via
		probe_resistance
	}
	# 其余内容是这个站点对普通访问者的样子
}
```

sing-box 客户端在 naive 出站上打开 `udp_over_tcp`：

```json
{
  "type": "naive",
  "tag": "naive-out",
  "server": "example.com",
  "server_port": 443,
  "username": "用户名",
  "password": "密码",
  "udp_over_tcp": true,
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

## UoT 的行为

- 支持协议版本 1 和 2，以及版本 2 的两种模式（逐包携带目的地址、固定目的地址）。用的是 sing 自己的编解码（`github.com/sagernet/sing/common/uot`），和 sing-box 保持一致。
- UDP 的目的地址由客户端逐包指定，所以同样受 `forward_proxy` 的 `ports` 与 `acl` 约束。默认的 ACL 拒绝内网地址，UDP 也一样。被拒绝的包只丢弃那一个，会话不断。
- 配置了 `upstream`（上级代理）时拒绝 UoT：HTTP 代理承载不了 UDP，而从本机直接发出去等于绕过了上级代理。
- 每个回包整帧一次写出。

## 自动构建

[`.github/workflows/build.yml`](.github/workflows/build.yml) 每天运行一次，也可以手动触发。只有出现新内容时才真的构建：上游 `naive` 分支有了新提交，或本仓库的补丁、构建脚本、sing 版本有改动。

一次构建做这些事：

1. 拉取上游，套上 `patch/` 里的补丁。
2. 按上游 `CADDY_VERSION` 指定的版本拉取 Caddy，打上上游自带的两个 Caddy 补丁（上游要求如此，直接用原版 Caddy 编不过）。
3. 跑补丁的单元测试，再用 xcaddy 编译 amd64 与 arm64。
4. 用**当前最新的 sing-box 正式版**做一次端到端测试：经 naive + UoT 收发 UDP。
5. 全部通过后发布，tag 形如 `naive-<上游提交>-uot-<补丁指纹>`。

任何一步失败都不会发布，GitHub 会给仓库所有者发邮件。

## 上游改动导致补丁套不上时

补丁对上游源码只改了一处：在 `forwardproxy.go` 的 `dialContextCheckACL` 里、解析出主机名之后，加一个判断。其余代码都在新增的文件里（`patch/uot.go`、`patch/uotrelay/`），不会和上游冲突。

重新生成 `patch/hook.patch`：

```bash
git clone https://github.com/klzgrad/forwardproxy /tmp/forwardproxy
cd /tmp/forwardproxy
git apply --3way /path/to/caddy-naive-uot/patch/hook.patch   # 有冲突就手工改 forwardproxy.go
git diff -- forwardproxy.go > /path/to/caddy-naive-uot/patch/hook.patch
```

然后在本仓库里跑一遍构建和测试，通过后提交。

## 本地构建

需要 git、Go（上游目前要求 1.26 以上）和 xcaddy：

```bash
go install github.com/caddyserver/xcaddy/cmd/xcaddy@latest
./build.sh            # 产物在 dist/
./test/smoke.sh       # 端到端测试，会下载 sing-box，只用到 127.0.0.0/8
```

`SING_VERSION` 固定了编译时使用的 sing 版本下限。

## 许可证

本仓库自己的文件按 Apache-2.0 授权，与上游 forwardproxy 相同。发布的二进制链接了 sing（GPL-3.0-or-later），因此二进制按 GPL-3.0 分发；对应的源码就是本仓库加上构建信息里列出的上游提交。
