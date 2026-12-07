# NPV 本机登记测试

本机版由 React + TypeScript + Vite、Go JSON API 和 SQLite 组成。在设备端注册时提交设备公钥。管理员逐台批准后排队登记，网关确认写入后才发放连接配置。管理员网页用于审批、查询登记结果、查看操作记录、重试和撤销设备。

## 在 Windows 启动

需要 Go（至少使用 `control-plane/go.mod` 声明的版本）和 Node.js 22.12+。在项目根目录打开 PowerShell。

```powershell
.\scripts\admin_local.ps1 -Action Start
```

在浏览器打开 <http://127.0.0.1:5173/lab>，填写邮箱、密码和设备名称注册。浏览器产生测试公钥。状态变为「可连接」后，可以领取标有 `simulated` 的配置。服务端点使用保留域名 `vpn.example.invalid`。

在第二个终端创建一个不同邮箱的管理员。终端会提示设置密码。

```powershell
.\scripts\admin_local.ps1 -Action CreateAdmin -Email admin@example.test
```

打开 <http://127.0.0.1:5173/> 登录。在「设备审批」核对公钥并批准，再回测试页查看状态。Go API 监听 `127.0.0.1:8080`，Vite 代理浏览器的同源 API 请求。SQLite 数据保存在 `control-plane/data/npv.sqlite`，已排除在 Git 之外。

在 Linux 或 WSL 上可分别用 `cd control-plane && go run . serve` 及 `cd admin-web && npm ci && npm run dev` 启动。创建管理员的命令是 `go run . create-admin --email admin@example.test`，在 `control-plane` 目录运行。

## 验证

```bash
cd control-plane
go test ./...
go vet ./...
```

```bash
cd admin-web
npm ci
npm run build
```

测试包含待审批隔离、批准、拒绝、来源 IP 与机型展示、重复提交、按所有者读取配置、失败重试、撤销后重启，以及网关回读检查。真实网关使用单独的 [服务器安装包](server-deploy.md)。
