# 安装 NPV 实验服务器

安装包面向专用的 **Ubuntu 24.04 LTS x86-64** 实例。它包含 Linux 程序、已编译的管理网页及安装配置。服务器通过 APT 安装 WireGuard、nftables 和 Caddy。手机通过 HTTPS 注册并提交公钥，网关读取实际 WireGuard 状态确认公钥和地址生效。手机私钥保存在手机的 Keychain。

实例需要可用的公网 IPv4、IPv6 和两种默认路由。在云防火墙放行 TCP 80、443 和 UDP 51820，保留已有 SSH 管理入口。安装器在已有 UFW 启用的情况下追加相应规则，并且只管理自己创建的 `npv0` 接口和 nftables 表。

手机可以直接使用公网 IPv4 注册。选用域名时，先把域名的 A 和 AAAA 记录指到服务器公网地址。

## 打包与安装

在 Windows 项目根目录运行：

```powershell
.\scripts\package_server.ps1
```

上传 `artifacts/npv-server-linux-amd64.tar.gz` 到服务器，解包后用实例的实际公网 IPv4 替换示例地址并安装。

```bash
tar -xzf npv-server-linux-amd64.tar.gz
cd npv-server
sudo bash install.sh --ip 203.0.113.10
```

IP 模式使用 Caddy 官方签名软件源安装支持 ACME 短期证书的版本。Caddy 向 Let's Encrypt 申请 IP 证书并自动续期，需持续保持验证端口可达。手机填写 `https://实际公网IPv4`。证书签发方式见 [Let's Encrypt 的 IP 证书说明](https://letsencrypt.org/2026/01/15/6day-and-ip-general-availability/)。

使用域名时，安装命令为 `sudo bash install.sh --domain vpn.example.com`，请换成自己的域名。单独校验安装包可运行 `bash install.sh --check-package`。

安装器在服务器本地生成 WireGuard 密钥，把私钥保存在 `/etc/wireguard/npv0.key`，账号及授权 SQLite 数据保存在 `/var/lib/npv-api/npv.sqlite`。重跑同一地址时复用密钥和数据库。备份这两项可保留实例的 VPN 身份和使用权限。

## 手机操作

在手机浏览器打开服务器的 HTTPS 地址即可看到登记步骤并复制地址。账号和设备登记在 NPV 内完成。

更新 NPV 真机版本，打开 **配置 → 注册或登记设备**，填入服务器 HTTPS 地址、邮箱、密码，然后点 **注册并登记**。已有账号使用 **登录并登记**。每台新设备都要等待管理员在网页批准。批准后点 **刷新状态**，公钥写入后可保存 VPN 配置，然后返回连接页连接。首次由 iOS 显示系统 VPN 授权提示。

## 网页管理

访问 `https://服务器地址/admin/`，也可以从首页进入。管理员在「设备审批」核对设备公钥后选择批准或拒绝。只有批准后才分配隧道地址并写入 WireGuard。已授权设备可以撤销，网关操作失败可以重试。拒绝或撤销的公钥不能通过重复登录恢复。升级保留已生效的授权，旧版未完成且没有审批记录的申请转为待审批。升级后请检查已有设备，撤销陌生授权。

「用户管理」显示邮箱、注册时间、最近一次成功的手机注册或登录时间及来源 IP、已授权设备数。设备详情列出最近一次提交的机型代号、iOS 与 App 版本、登记来源 IP、隧道地址及 WireGuard 最近看到的对端 IP。旧设备用新版 App 重新登录并登记可补充资料。只存最近登录和登记信息，随账号或设备记录保留。对端 IP 按需读取，可能是旧值、共享出口或 VPN 地址。系统不采集浏览记录。操作日志显示最近 100 条设备事件。

公开注册不会自动获得接入或管理权限。邮箱未做验证，手机资料为自行上报，审批前应通过可信渠道比对完整公钥。请限制管理员范围并保护数据库及备份。

### 首次设置 root

如需使用独立的网页账号 `root`，在服务器终端运行下列命令，按提示设置一次性初始密码。它只在本机设置页有效，24 小时后过期。过期后可在完成首次设置之前重新运行命令。程序只保存加盐哈希，不会修改 Linux 的 root 密码。

```bash
sudo -u npv-api /usr/local/libexec/npv/npv-control init-root --db /var/lib/npv-api/npv.sqlite
```

在电脑运行 `ssh -N -L 127.0.0.1:15173:127.0.0.1:5173 USER@SERVER_IP`。打开 <http://127.0.0.1:15173/?setup=1>，输入初始密码并设置至少 12 位的新密码。之后使用新密码登录公网管理页。首次设置完成后重新运行安装器不会重置账号。

### 使用邮箱作为管理员账号

安装时可加 `--admin-email admin@example.com` 设置独立管理员，或在服务器以后创建：

```bash
sudo -u npv-api /usr/local/libexec/npv/npv-control create-admin --db /var/lib/npv-api/npv.sqlite --email admin@example.com
```

如果指定一个已注册的手机账号兼任管理员，可在服务器本地执行下列命令，替换为已核实的邮箱。撤销兼任权限时把 `grant-admin` 换成 `revoke-admin`，该账号的会话会同时失效。

```bash
sudo -u npv-api /usr/local/libexec/npv/npv-control grant-admin --db /var/lib/npv-api/npv.sqlite --email owner@example.com
```

也可从电脑打开 SSH 端口转发，在原连接保持期间访问 <http://127.0.0.1:5173/>：

```bash
ssh -N -L 5173:127.0.0.1:5173 USER@SERVER_IP
```

管理员网页登录使用独立 Cookie。普通手机会话无法调用审批接口。

## 安装检查

```bash
sudo systemctl status wg-quick@npv0 npv-gateway npv-api npv-edge
sudo wg show npv0 allowed-ips
curl -i "https://$(cat /etc/npv/domain)/api/v1/devices"
```

未登录的 HTTPS 查询应返回 401。注册前后用 `wg show npv0 allowed-ips` 对照观察公钥及地址。真机连接后按 [验收说明](phase1-validation.md) 核对握手和实际网络行为。
