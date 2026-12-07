import { useEffect, useRef, useState } from 'react'
import type { FormEvent } from 'react'
import { api, ApiError, errorLabel } from './api'
import type { Account, ConnectionConfig, Device } from './api'
import { CredentialsForm, Empty, Panel, Status } from './components'

type Session = { account: Account; token: string }

async function newLabKey() {
  const generated = await crypto.subtle.generateKey({ name: 'X25519' }, false, ['deriveBits'])
  const keyPair = generated as CryptoKeyPair
  const raw = new Uint8Array(await crypto.subtle.exportKey('raw', keyPair.publicKey))
  return btoa(String.fromCharCode(...raw))
}

export function Lab() {
  const [session, setSession] = useState<Session>()
  const [register, setRegister] = useState(true)
  const [devices, setDevices] = useState<Device[]>([])
  const [configuration, setConfiguration] = useState<{ id: number; value: ConnectionConfig }>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const publicKey = useRef<string | null>(null)
  const request = useRef<AbortController | null>(null)

  async function run(operation: () => Promise<void>) {
    setBusy(true)
    setError('')
    try {
      await operation()
    } catch (error) {
      setError(errorLabel(error))
    } finally {
      setBusy(false)
    }
  }

  async function authenticate(email: string, password: string, name: string) {
    await run(async () => {
      if (register) {
        if (!publicKey.current) publicKey.current = await newLabKey()
        setSession(await api<Session>('/api/v1/register', { body: { email, password, name, publicKey: publicKey.current } }))
      } else {
        setSession(await api<Session>('/api/v1/login', { body: { email, password } }))
      }
    })
  }

  useEffect(() => {
    if (!session) return
    async function poll(token: string) {
      request.current?.abort()
      const controller = new AbortController()
      request.current = controller
      try {
        const next = await api<Device[]>('/api/v1/devices', { token, signal: controller.signal })
        if (!controller.signal.aborted) {
          setDevices(next)
          setConfiguration(current => current && next.some(d => d.id === current.id && d.status === 'active') ? current : undefined)
        }
      } catch (error) {
        if (controller.signal.aborted) return
        if (error instanceof ApiError && error.status === 401) {
          setSession(undefined)
          setConfiguration(undefined)
          setDevices([])
          publicKey.current = null
        }
        setError(errorLabel(error))
      }
    }
    void poll(session.token)
    const timer = window.setInterval(() => void poll(session.token), 2500)
    return () => {
      window.clearInterval(timer)
      request.current?.abort()
    }
  }, [session])

  async function requestDevice(event: FormEvent<HTMLFormElement>, token: string) {
    event.preventDefault()
    const name = String(new FormData(event.currentTarget).get('name'))
    await run(async () => {
      if (!publicKey.current) publicKey.current = await newLabKey()
      request.current?.abort()
      const device = await api<Device>('/api/v1/devices', { token, body: { name, publicKey: publicKey.current } })
      setDevices(current => current.some(d => d.id === device.id) ? current : [device, ...current])
    })
  }

  async function loadConfig(device: Device, token: string) {
    await run(async () => {
      setConfiguration(undefined)
      const value = await api<ConnectionConfig>(`/api/v1/devices/${device.id}/configuration`, { token })
      setConfiguration({ id: device.id, value })
    })
  }

  async function logout(token: string) {
    await run(async () => {
      await api('/api/v1/logout', { token, body: {} })
      request.current?.abort()
      setSession(undefined)
      setDevices([])
      setConfiguration(undefined)
      publicKey.current = null
    })
  }

  return <main className="entry lab">
    <div className="entry-links"><a href="/">← 管理后台</a><span className="lab-mark">本机模拟</span></div>
    <h1>设备端测试</h1>
    <p className="entry-copy">模拟手机注册、提交公钥、等待网页审批和领取配置。</p>
    {error && <p className="error" role="alert">{error}</p>}
    {!session ? <Panel title={register ? '注册账号' : '登录账号'}
      aside={<button onClick={() => { setRegister(!register); setError('') }} disabled={busy}>{register ? '已有账号，登录' : '注册新账号'}</button>}>
      <CredentialsForm submit={authenticate} busy={busy} label={register ? '注册' : '登录'} nameField={register} />
    </Panel> : <>
      <Panel title="重新登记或添加设备" aside={<button disabled={busy} onClick={() => void logout(session.token)}>退出登录</button>}>
        <p className="subtle">{session.account.email}</p>
        <form className="form-stack" onSubmit={event => void requestDevice(event, session.token)}>
          <label>设备名称<input name="name" required maxLength={40} placeholder="例如：我的 iPhone" /></label>
          <div className="entry-links">
            <button className="primary" disabled={busy}>登记公钥</button>
            <button type="button" disabled={busy} onClick={() => { publicKey.current = null; setError('') }}>下次登记使用新密钥</button>
          </div>
        </form>
      </Panel>
      <Panel title="我的设备">
        {devices.length ? <ul className="my-devices">{devices.map(device => <li key={device.id}>
          <span>{device.name}</span><Status status={device.status} />
          {device.status === 'active' && <button type="button" disabled={busy}
            onClick={() => void loadConfig(device, session.token)}>领取配置</button>}
        </li>)}</ul> : <Empty>暂无设备</Empty>}
      </Panel>
      {configuration && devices.some(device => device.id === configuration.id && device.status === 'active') &&
        <Panel title="模拟连接配置"><pre>{JSON.stringify(configuration.value, null, 2)}</pre></Panel>}
    </>}
  </main>
}
