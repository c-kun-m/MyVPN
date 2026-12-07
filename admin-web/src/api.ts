export type Account = { id: number; email: string; role: 'admin' | 'user' }
export type DeviceStatus =
  | 'pending' | 'provisioning' | 'active' | 'apply_failed' | 'rejected'
  | 'revoking' | 'revoke_failed' | 'revoked'
export type Device = {
  id: number; name: string; owner: string; status: DeviceStatus
  createdAt: number; updatedAt: number
}
export type AdminDevice = Device & { publicKey: string; model: string; osVersion: string; appVersion: string
  sourceIp: string; reportedAt: number; endpointIp: string; fingerprint: string; ipv4?: string; ipv6?: string }
export type Decision = 'approve' | 'reject' | 'revoke' | 'retry'
export type AuditEntry = { id: number; actor: string; device: string; action: string; at: number }
export type AccountRow = Account & { createdAt: number; devices: number; loginIp: string; loggedInAt: number }
export type Dashboard = {
  mode: 'simulated' | 'wireguard'; devices: AdminDevice[]; users: AccountRow[]; audit: AuditEntry[]
}
export type ConnectionConfig = {
  mode: 'simulated'; name: string; host: string; port: number; serverPublicKey: string
  ipv4Address: string; ipv6Address: string; dns: string[]
}

export class ApiError extends Error {
  constructor(readonly status: number, readonly code: string) {
    super(code)
  }
}

const errorLabels: Record<string, string> = {
  invalid_setup_password: '新密码需为 12–128 字节，且不能与初始密码相同。',
  setup_unavailable: '初始密码错误、已过期或已完成设置。已设置密码时请直接打开管理平台登录。',
  invalid_credentials_format: '请检查账号，密码需为 12–128 字节。',
  invalid_login: '账号或密码有误。',
  rate_limited: '尝试次数过多，请稍后再试。',
  conflict: '邮箱、公钥或设备状态有冲突。已有账号时请登录。',
  capacity_reached: '已达到可分配的地址或设备上限。',
  login_required: '会话已过期，请重新登录。',
  device_not_active: '设备获准接入后才可以领取配置。',
  invalid_device: '设备名称或公钥格式有误。',
  not_found: '找不到对应的设备。',
}

export function errorLabel(error: unknown) {
  if (error instanceof ApiError) return errorLabels[error.code] ?? '请求失败，请稍后重试。'
  return '无法连接管理服务，请检查网络或稍后重试。'
}

export async function api<T>(path: string, options: { body?: unknown; token?: string; signal?: AbortSignal } = {}): Promise<T> {
  const headers = new Headers({ Accept: 'application/json' })
  if (options.body !== undefined) headers.set('Content-Type', 'application/json')
  if (options.token) headers.set('Authorization', `Bearer ${options.token}`)
  const response = await fetch(path, {
    method: options.body === undefined ? 'GET' : 'POST',
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
    credentials: 'same-origin',
    headers,
    signal: options.signal,
  })
  if (!response.ok) {
    const result = await response.json().catch(() => ({}))
    throw new ApiError(response.status, result.error ?? 'unavailable')
  }
  return response.status === 204 ? undefined as T : response.json()
}

export const statusLabels: Record<DeviceStatus, string> = {
  pending: '待审批', provisioning: '正在登记', active: '可连接', apply_failed: '登记失败',
  rejected: '已拒绝', revoking: '撤销中', revoke_failed: '撤销失败', revoked: '已撤销',
}
