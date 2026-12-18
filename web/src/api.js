// 统一 HTTP 封装：超时、网络错误包装、错误 envelope 解包。
// 非 GET 请求自动携带 X-Requested-With（管理端变更接口的 CSRF 纵深防御要求）。
export class ApiError extends Error {
  constructor(message, code) {
    super(message)
    this.code = code
  }
}

async function request(path, options = {}, timeoutMs = 15000) {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), timeoutMs)
  const method = (options.method || 'GET').toUpperCase()
  const isFormData = typeof FormData !== 'undefined' && options.body instanceof FormData
  try {
    const resp = await fetch(path, {
      ...options,
      signal: controller.signal,
      headers: {
        ...(method !== 'GET' && method !== 'HEAD'
          ? { 'X-Requested-With': 'XMLHttpRequest' }
          : {}),
        ...(options.body && !isFormData ? { 'Content-Type': 'application/json' } : {}),
        ...(options.headers || {}),
      },
    })
    let body = null
    const text = await resp.text()
    if (text) {
      try {
        body = JSON.parse(text)
      } catch {
        body = null
      }
    }
    if (!resp.ok) {
      const err = body && body.error
      throw new ApiError(
        (err && err.message) || `请求失败（HTTP ${resp.status}）`,
        (err && err.code) || `http_${resp.status}`,
      )
    }
    return body && body.data !== undefined ? body.data : body
  } catch (e) {
    if (e instanceof ApiError) throw e
    if (e.name === 'AbortError') throw new ApiError('请求超时，请检查网络后重试', 'timeout')
    throw new ApiError('无法连接后端服务，请确认服务已启动', 'network')
  } finally {
    clearTimeout(timer)
  }
}

// ---- 认证 ----
export const login = (username, password) =>
  request('/api/auth/login', { method: 'POST', body: JSON.stringify({ username, password }) })
export const logout = () => request('/api/auth/logout', { method: 'POST' })
export const getMe = () => request('/api/auth/me')
export const changePassword = (oldPassword, newPassword) =>
  request('/api/auth/change-password', {
    method: 'POST',
    body: JSON.stringify({ old_password: oldPassword, new_password: newPassword }),
  })
export const feishuLoginURL = (next) =>
  `/api/auth/feishu/start${next ? `?next=${encodeURIComponent(next)}` : ''}`
export const getFeishuEnabled = () =>
  request('/api/auth/feishu/enabled').then((d) => !!d.enabled)

// ---- GitHub 登录 ----
// device = 设备码模式（CLI/局域网，不需要公网回调）；oauth = 授权码回调模式
export const getGithubEnabled = () =>
  request('/api/auth/github/enabled').then((d) => ({
    enabled: !!(d && d.enabled),
    mode: (d && d.mode) || 'device',
  }))
export const githubLoginURL = (next) =>
  `/api/auth/github/start${next ? `?next=${encodeURIComponent(next)}` : ''}`
export const startGithubDevice = () =>
  request('/api/auth/github/device/start', { method: 'POST' })
export const pollGithubDevice = (id) =>
  request('/api/auth/github/device/poll', {
    method: 'POST',
    body: JSON.stringify({ id }),
  })

// ---- 人脸登录 ----
export const getFaceEnabled = () =>
  request('/api/auth/face/enabled').then((d) => !!(d && d.enabled))

function faceForm(image) {
  const form = new FormData()
  form.append('image', image, 'face.jpg')
  return form
}

export const faceLogin = (image) =>
  request('/api/auth/face/login', { method: 'POST', body: faceForm(image) }, 30000)
export const getFaceStatus = () => request('/api/auth/face/status')
export const enrollFace = (images) => {
  const form = new FormData()
  images.forEach((image, index) => form.append('image', image, `face-${index}.jpg`))
  return request('/api/auth/face/enroll', { method: 'POST', body: form }, 60000)
}
export const deleteFace = () => request('/api/auth/face/enroll', { method: 'DELETE' })

// ---- 应用入口 ----
export const getApps = () => request('/api/apps')
// 匿名访客可见的公开链接（无需登录）
export const getPublicLinks = () =>
  request('/api/public/links').then((d) => (d && d.links) || [])

// ---- 管理端：用户 ----
export const getUsers = () => request('/api/admin/users')
export const createUser = (user) =>
  request('/api/admin/users', { method: 'POST', body: JSON.stringify(user) })
export const updateUser = (id, patch) =>
  request(`/api/admin/users/${id}`, { method: 'PUT', body: JSON.stringify(patch) })
export const deleteUser = (id) => request(`/api/admin/users/${id}`, { method: 'DELETE' })
export const resetPassword = (id, password) =>
  request(`/api/admin/users/${id}/reset-password`, {
    method: 'POST',
    body: JSON.stringify({ password }),
  })

// ---- 管理端：用户组 ----
export const getGroups = () => request('/api/admin/groups')
export const createGroup = (group) =>
  request('/api/admin/groups', { method: 'POST', body: JSON.stringify(group) })
export const deleteGroup = (id) => request(`/api/admin/groups/${id}`, { method: 'DELETE' })

// ---- 管理端：链接（纯链接应用入口） ----
export const getLinks = () => request('/api/admin/links')
export const createLink = (link) =>
  request('/api/admin/links', { method: 'POST', body: JSON.stringify(link) })
export const updateLink = (id, patch) =>
  request(`/api/admin/links/${id}`, { method: 'PUT', body: JSON.stringify(patch) })
export const deleteLink = (id) => request(`/api/admin/links/${id}`, { method: 'DELETE' })

// ---- 管理端：代理路由（单隧道 Hub 模式）----
export const getRoutes = () => request('/api/admin/routes')
export const createRoute = (route) =>
  request('/api/admin/routes', { method: 'POST', body: JSON.stringify(route) })
export const updateRoute = (id, patch) =>
  request(`/api/admin/routes/${id}`, { method: 'PUT', body: JSON.stringify(patch) })
export const deleteRoute = (id) => request(`/api/admin/routes/${id}`, { method: 'DELETE' })

// ---- 管理端：客户端 ----
export const getClients = () => request('/api/admin/clients')
export const createClient = (meta) =>
  request('/api/admin/clients', { method: 'POST', body: JSON.stringify(meta) })
export const updateClient = (id, patch) =>
  request(`/api/admin/clients/${id}`, { method: 'PUT', body: JSON.stringify(patch) })
export const resetClientSecret = (id) =>
  request(`/api/admin/clients/${id}/reset-secret`, { method: 'POST' })

// ---- 管理端：initial access token ----
export const getInitialTokens = () => request('/api/admin/initial-tokens')
export const createInitialToken = (remark, days) =>
  request('/api/admin/initial-tokens', {
    method: 'POST',
    body: JSON.stringify({ remark, days }),
  })
export const revokeInitialToken = (id) =>
  request(`/api/admin/initial-tokens/${id}`, { method: 'DELETE' })

// ---- 管理端：审计 / 设置 ----
export const getAudit = (page, pageSize, action, actor) => {
  const q = new URLSearchParams({ page, page_size: pageSize })
  if (action) q.set('action', action)
  if (actor) q.set('actor', actor)
  return request(`/api/admin/audit?${q}`)
}
export const getSettings = () => request('/api/admin/settings')
export const saveSettings = (settings) =>
  request('/api/admin/settings', { method: 'PUT', body: JSON.stringify(settings) })

// ---- 版本与自更新 ----
export const getVersion = () => request('/api/version')
export const checkUpdate = () => request('/api/admin/update/check')
// 升级在服务端同步完成下载 + SHA256 校验 + 替换，慢链路下可达数分钟：
// 前端以 6 分钟超时等待（服务端下载超时为 5 分钟），成功后页面短暂不可用属预期。
export const upgrade = () => request('/api/admin/upgrade', { method: 'POST' }, 360000)
