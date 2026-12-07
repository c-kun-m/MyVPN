import { useCallback, useEffect, useRef, useState } from 'react'
import { api, ApiError, errorLabel, statusLabels } from './api'
import type { Account, AdminDevice, Dashboard, Decision, DeviceStatus } from './api'
import { CredentialsForm, DeviceDialog, Empty, formatDate, Panel, Status } from './components'

const pages = {
  devices: '设备审批', accounts: '用户管理', audit: '操作日志',
}
type Page = keyof typeof pages
const auditLabels: Record<string, string> = {
  requested: '提交公钥', approve: '批准接入', reject: '拒绝申请', revoke: '请求撤销', retry: '重试',
  active: '公钥已登记', revoked: '公钥已移除', apply_failed: '登记失败', revoke_failed: '撤销失败',
}

function RootSetup({ login }: { login: (name: string, password: string) => Promise<void> }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  return <main className="entry">
    <span className="eyebrow">NPV CONTROL PANEL</span>
    <h1>设置管理员密码</h1>
    <p className="entry-copy">首次设置只在本机进行。保存后，初始密码立即失效，今后用新密码登录管理平台。</p>
    <section className="panel entry-panel">
      {error && <p className="error" role="alert">{error}</p>}
      <form className="form-stack" method="post" onSubmit={async event => {
        event.preventDefault()
        const form = new FormData(event.currentTarget)
        const code = String(form.get('code'))
        const password = String(form.get('password'))
        if (password !== form.get('confirm')) { setError('两次输入的新密码不一致。'); return }
        setBusy(true)
        setError('')
        try {
          await api('/api/admin/setup', { body: { code, password } })
          window.history.replaceState(null, '', window.location.pathname)
          await login('root', password)
        } catch (reason) {
          setError(errorLabel(reason))
        } finally {
          setBusy(false)
        }
      }}>
        <label>管理员账号<input name="username" value="root" readOnly autoComplete="username" /></label>
        <label>初始密码<input name="code" type="password" required autoComplete="one-time-code" /></label>
        <label>新密码（至少 12 位）<input name="password" type="password" required minLength={12} maxLength={128} autoComplete="new-password" /></label>
        <label>确认新密码<input name="confirm" type="password" required minLength={12} maxLength={128} autoComplete="new-password" /></label>
        <button className="primary" disabled={busy}>{busy ? '正在保存…' : '保存并登录'}</button>
      </form>
    </section>
  </main>
}

export function Admin() {
  const [account, setAccount] = useState<Account | null>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [sessionCheck, setSessionCheck] = useState(0)
  useEffect(() => {
    const request = new AbortController()
    api<Account>('/api/admin/session', { signal: request.signal }).then(setAccount).catch(reason => {
      if (request.signal.aborted) return
      if (!(reason instanceof ApiError && reason.status === 401)) setError(errorLabel(reason))
      setAccount(null)
    })
    return () => request.abort()
  }, [sessionCheck])

  const expire = useCallback(() => {
    setError('会话已过期，请重新登录。')
    setAccount(null)
  }, [])

  async function login(email: string, password: string) {
    setBusy(true)
    setError('')
    try {
      setAccount(await api<Account>('/api/admin/login', { body: { email, password } }))
    } catch (error) {
      setError(errorLabel(error))
    } finally {
      setBusy(false)
    }
  }

  async function logout() {
    await api('/api/admin/logout', { body: {} })
    setError('')
    setAccount(null)
  }

  if (account === undefined) return <main className="entry"><Empty>检查登录状态…</Empty></main>
  const local = ['localhost', '127.0.0.1', '[::1]'].includes(window.location.hostname)
  if (!account && local && new URLSearchParams(window.location.search).get('setup') === '1') return <RootSetup login={login} />
  if (!account) return <main className="entry">
    <span className="eyebrow">NPV CONTROL PANEL</span>
    <h1>管理后台</h1>
    <p className="entry-copy">登录后可审批设备、查看用户和 IP 信息、撤销接入权限。</p>
    <section className="panel entry-panel">
      {error && <p className="error" role="alert">{error}</p>}
      <CredentialsForm admin submit={login} busy={busy} label="管理员登录" />
    </section>
    <button type="button" onClick={() => { setError(''); setSessionCheck(count => count + 1) }}>重新检查连接</button>
  </main>
  return <Console account={account} onExpire={expire} logout={logout} />
}

function DeviceTable({ devices, onSelect }: { devices: AdminDevice[]; onSelect: (id: number) => void }) {
  if (!devices.length) return <Empty>没有符合条件的设备</Empty>
  return <div className="table-wrap"><table>
    <thead><tr><th>设备</th><th>账号</th><th>状态</th><th className="optional">申请时间</th><th>操作</th></tr></thead>
    <tbody>{devices.map(device => <tr key={device.id}>
      <td>{device.name}<small>{device.model || '机型暂无'}</small></td><td>{device.owner}<small>{device.sourceIp || '登记 IP 暂无'}</small></td><td><Status status={device.status} /></td>
      <td className="optional">{formatDate(device.createdAt)}</td>
      <td><button type="button" className={device.status === 'pending' ? 'primary' : ''} onClick={() => onSelect(device.id)}>{device.status === 'pending' ? '审批' : '详情'}</button></td>
    </tr>)}</tbody>
  </table></div>
}

function Console({ account, onExpire, logout }: { account: Account; onExpire: () => void; logout: () => Promise<void> }) {
  const [page, setPage] = useState<Page>('devices')
  const [data, setData] = useState<Dashboard>()
  const [error, setError] = useState('')
  const [filter, setFilter] = useState<DeviceStatus | ''>('')
  const [selected, setSelected] = useState<number>()
  const [working, setWorking] = useState(false)
  const [decisionError, setDecisionError] = useState('')
  const refreshRequest = useRef<AbortController | null>(null)

  const refresh = useCallback(async () => {
    refreshRequest.current?.abort()
    const controller = new AbortController()
    refreshRequest.current = controller
    try {
      const next = await api<Dashboard>('/api/admin/dashboard', { signal: controller.signal })
      if (!controller.signal.aborted) {
        setData(next)
        setError('')
      }
    } catch (error) {
      if (controller.signal.aborted) return
      if (error instanceof ApiError && error.status === 401) onExpire()
      else setError(errorLabel(error))
    }
  }, [onExpire])

  useEffect(() => {
    void refresh()
    const timer = window.setInterval(refresh, 5000)
    return () => {
      window.clearInterval(timer)
      refreshRequest.current?.abort()
    }
  }, [refresh])

  function select(id: number) {
    setDecisionError('')
    setSelected(id)
  }

  async function decide(action: Decision) {
    if (selected === undefined || working) return
    setWorking(true)
    setDecisionError('')
    try {
      await api<AdminDevice>(`/api/admin/devices/${selected}/decision`, { body: { action } })
      await refresh()
      setSelected(undefined)
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) onExpire()
      else {
        setDecisionError(errorLabel(error))
        await refresh()
      }
    } finally {
      setWorking(false)
    }
  }

  const devices = [...(data?.devices ?? [])].sort((a,b) => Number(b.status === 'pending') - Number(a.status === 'pending'))
  const pending = devices.filter(d => d.status === 'pending').length
  const current = data?.devices.find(device => device.id === selected)
  return <div className="console">
    <aside className="sidebar">
      <a className="brand" href="./" aria-label="NPV 管理后台首页"><span className="brand-mark">N</span>NPV 管理后台</a>
      <nav aria-label="后台导航">
        {(Object.keys(pages) as Page[]).map(item => <button type="button" key={item}
          aria-current={item === page ? 'page' : undefined}
          onClick={() => setPage(item)}>{pages[item]}</button>)}
      </nav>
      {data?.mode === 'simulated' && <div className="sidebar-bottom"><a href="/lab">设备端测试页 ↗</a><span>本机模拟网关</span></div>}
    </aside>
    <main className="workspace">
      <header className="workspace-header">
        <h1>{pages[page]}</h1>
        <div className="identity"><span>{account.email}</span><button type="button" onClick={() => logout().catch(reason => {
          if (reason instanceof ApiError && reason.status === 401) onExpire()
          else setError(errorLabel(reason))
        })}>退出</button></div>
      </header>
      {error && <p className="error" role="alert">{error}</p>}
      {!data && !error && <Empty>读取后台数据…</Empty>}
      {data && page === 'devices' && <Panel title={`设备列表 · ${pending} 台待审批`} aside={<label className="inline-label">状态
        <select value={filter} onChange={event => setFilter(event.target.value as DeviceStatus | '')}>
          <option value="">全部</option>
          {Object.entries(statusLabels).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </select></label>}>
        <p className="subtle">新设备需要逐台批准。批准前请通过可信渠道核对手机上显示的公钥。</p>
        <DeviceTable devices={filter ? devices.filter(device => device.status === filter) : devices} onSelect={select} />
      </Panel>}
      {data && page === 'accounts' && <Panel title="注册用户">
        {data.users.length ? <div className="table-wrap"><table><thead><tr><th>邮箱</th><th>注册时间</th><th>最近手机登录</th><th>登录来源 IP</th><th>已授权设备</th></tr></thead>
          <tbody>{data.users.map(user => <tr key={user.id}><td>{user.email}</td><td>{formatDate(user.createdAt)}</td><td>{user.loggedInAt ? formatDate(user.loggedInAt) : '暂无'}</td><td>{user.loginIp || '暂无'}</td><td>{user.devices}</td></tr>)}</tbody></table></div> : <Empty>暂无注册用户</Empty>}
      </Panel>}
      {data && page === 'audit' && <Panel title="最近操作" aside={<span className="subtle">最近 100 条</span>}>
        {data.audit.length ? <div className="table-wrap"><table><thead><tr><th>时间</th><th>操作人</th><th>动作</th><th>设备</th></tr></thead>
          <tbody>{data.audit.map(event => <tr key={event.id}><td>{formatDate(event.at)}</td><td>{event.actor === 'gateway' ? '网关' : event.actor}</td><td>{auditLabels[event.action] ?? event.action}</td><td>{event.device}</td></tr>)}</tbody></table></div> : <Empty>暂无操作记录</Empty>}
      </Panel>}
    </main>
    {current && <DeviceDialog device={current} busy={working} error={decisionError} onClose={() => setSelected(undefined)} onDecision={decide} />}
  </div>
}
