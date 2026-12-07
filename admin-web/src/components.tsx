import { useEffect, useRef } from 'react'
import type { FormEvent, ReactNode } from 'react'
import type { AdminDevice, Decision, DeviceStatus } from './api'
import { statusLabels } from './api'

export function Status({ status }: { status: DeviceStatus }) {
  return <span className={`status status-${status}`}>{statusLabels[status]}</span>
}

const dateTime = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' })
export const formatDate = (unix: number) => unix > 0 ? dateTime.format(unix * 1000) : '—'

export function Empty({ children }: { children: ReactNode }) {
  return <p className="empty">{children}</p>
}

export function Panel({ title, aside, children }: { title: string; aside?: ReactNode; children: ReactNode }) {
  return <section className="panel"><div className="panel-header"><h2>{title}</h2>{aside}</div>{children}</section>
}

export function CredentialsForm({ submit, busy, label, nameField, admin }: {
  submit: (email: string, password: string, name: string) => Promise<void>; busy: boolean; label: string; nameField?: boolean; admin?: boolean
}) {
  async function onSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    await submit(String(data.get('email')), String(data.get('password')), String(data.get('name') ?? ''))
  }
  return <form className="form-stack" onSubmit={onSubmit}>
    <label>{admin ? '管理员账号或邮箱' : '邮箱'}<input name="email" type={admin ? 'text' : 'email'} required autoComplete="username" maxLength={254} /></label>
    <label>密码<input name="password" type="password" required minLength={12} maxLength={128}
      autoComplete={label === '注册' ? 'new-password' : 'current-password'} /></label>
    {nameField && <label>设备名称<input name="name" required maxLength={40} /></label>}
    <button className="primary" disabled={busy}>{busy ? '处理中…' : label}</button>
  </form>
}

export function DeviceDialog({ device, busy, error, onClose, onDecision }: {
  device: AdminDevice; busy: boolean; error: string
  onClose: () => void; onDecision: (action: Decision) => void
}) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const dialog = ref.current
    if (!dialog) return
    dialog.showModal()
    return () => dialog.close()
  }, [])
  return <dialog ref={ref} onCancel={event => { event.preventDefault(); if (!busy) onClose() }} aria-labelledby="device-title">
    <div className="dialog-header"><h2 id="device-title">{device.name}</h2><Status status={device.status} /></div>
    <dl>
      <dt>账号</dt><dd>{device.owner}</dd>
      <dt>申请时间</dt><dd>{formatDate(device.createdAt)}</dd>
      <dt>机型代号</dt><dd>{device.model || '暂无'}</dd>
      <dt>iOS 版本</dt><dd>{device.osVersion || '暂无'}</dd>
      <dt>NPV 版本</dt><dd>{device.appVersion || '暂无'}</dd>
      <dt>最近登记</dt><dd>{device.reportedAt ? formatDate(device.reportedAt) : '暂无'}</dd>
      <dt>登记来源 IP</dt><dd>{device.sourceIp || '暂无'}</dd>
      <dt>最近连接 IP</dt><dd>{device.endpointIp || '暂无'}</dd>
      <dt>设备公钥</dt><dd><code>{device.publicKey}</code></dd>
      <dt>SHA-256</dt><dd><code>{device.fingerprint}</code></dd>
      {device.ipv4 && <><dt>隧道 IPv4</dt><dd>{device.ipv4}</dd><dt>隧道 IPv6</dt><dd>{device.ipv6}</dd></>}
    </dl>
    <p className="subtle">邮箱未经验证，设备资料由手机上报。最近连接 IP 来自 WireGuard，可能已过期，不能据此判断设备在线。</p>
    {device.status === 'pending' && <p>请核对手机上的完整公钥。批准后服务器会分配隧道地址并允许这台设备接入。</p>}
    {error && <p className="error" role="alert">{error}</p>}
    <div className="dialog-actions">
      <button type="button" disabled={busy} onClick={onClose}>关闭</button>
      {device.status === 'pending' && <>
        <button type="button" className="danger" disabled={busy} onClick={() => { if (window.confirm('拒绝后该公钥将无法接入。确认拒绝这台设备？')) onDecision('reject') }}>拒绝</button>
        <button type="button" className="primary" disabled={busy} onClick={() => onDecision('approve')}>批准接入</button>
      </>}
      {(device.status === 'active' || device.status === 'apply_failed') &&
        <button type="button" className="danger" disabled={busy} onClick={() => { if (window.confirm('撤销会中断这台设备的接入，并停用此公钥。确认撤销？')) onDecision('revoke') }}>撤销权限</button>}
      {(device.status === 'apply_failed' || device.status === 'revoke_failed') &&
        <button type="button" className="primary" disabled={busy} onClick={() => onDecision('retry')}>重试</button>}
    </div>
  </dialog>
}
