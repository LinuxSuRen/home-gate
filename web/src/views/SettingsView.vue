<script setup>
import { ref, onMounted } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { getSettings, saveSettings, getVersion, checkUpdate, upgrade } from '../api'

const feishuAppID = ref('')
const feishuAppSecret = ref('')
const feishuCallback = ref('')
const githubClientID = ref('')
const githubClientSecret = ref('')
const githubMode = ref('device')
const githubCallback = ref('')
const githubSaving = ref(false)
const httpProxyURL = ref('')
const httpProxyUsername = ref('')
const httpProxyPassword = ref('')
const httpProxyPasswordSet = ref(false)
const httpProxySaving = ref(false)
const httpsEnabled = ref(false)
const httpsPort = ref(8443)
const httpsSaving = ref(false)
const faceLoginEnabled = ref(false)
const faceServerURL = ref('')
const faceAPIToken = ref('')
const faceTokenSet = ref(false)
const faceThreshold = ref(0.45)
const faceMargin = ref(0.05)
const faceSaving = ref(false)
const oidcEndpoints = ref({})
const saving = ref(false)
const sessionTTL = ref(24)
const sessionSaving = ref(false)
const ver = ref(null)
const updateInfo = ref(null)
const checking = ref(false)
const upgrading = ref(false)

onMounted(async () => {
  try {
    const s = await getSettings()
    feishuAppID.value = s.feishu_app_id || ''
    feishuCallback.value = s.feishu_callback || ''
    githubClientID.value = s.github_client_id || ''
    githubMode.value = s.github_mode || 'device'
    githubCallback.value = s.github_callback || ''
    httpProxyURL.value = s.http_proxy_url || ''
    httpProxyUsername.value = s.http_proxy_username || ''
    httpProxyPasswordSet.value = !!s.http_proxy_password_set
    httpsEnabled.value = !!s.https_enabled
    httpsPort.value = s.https_port || 8443
    faceLoginEnabled.value = !!s.face_login_enabled
    faceServerURL.value = s.face_server_url || ''
    faceTokenSet.value = !!s.face_api_token_set
    faceThreshold.value = s.face_threshold || 0.45
    faceMargin.value = s.face_margin !== undefined ? s.face_margin : 0.05
    sessionTTL.value = s.session_ttl_hours || 24
    oidcEndpoints.value = { ...(s.oidc_endpoints || {}), scope: s.oidc_scope || 'openid profile email' }
  } catch (e) {
    ElMessage.error(e.message)
  }
  try {
    ver.value = await getVersion()
  } catch {
    ver.value = null
  }
})

async function doCheckUpdate() {
  checking.value = true
  updateInfo.value = null
  try {
    updateInfo.value = await checkUpdate()
    if (updateInfo.value.container) {
      ElMessage.warning('检测到容器部署，请通过更新镜像升级')
    }
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    checking.value = false
  }
}

async function doUpgrade() {
  const target = updateInfo.value && updateInfo.value.latest
  try {
    await ElMessageBox.confirm(
      `将升级到 ${target || '最新版本'}。下载与完整性校验可能需要数分钟，期间请勿关闭页面；` +
        '完成后服务自动重启，短暂不可访问属正常现象。',
      '一键升级',
      { type: 'warning' },
    )
  } catch {
    return
  }
  upgrading.value = true
  try {
    const res = await upgrade()
    ElMessage.success(`已升级到 ${res.upgraded_to || target || '新版本'}，等待服务重启完成…`)
    // 服务重启期间不可达：轮询 /healthz 直到恢复（最长约 1 分钟）再刷新页面
    for (let i = 0; i < 30; i++) {
      try {
        const resp = await fetch('/healthz', { cache: 'no-store' })
        if (resp.ok) break
      } catch {
        /* 重启中，继续等待 */
      }
      await new Promise((resolve) => setTimeout(resolve, 2000))
    }
    location.reload()
  } catch (e) {
    ElMessage.error(e.message)
    upgrading.value = false
  }
}

const endpointLabels = [
  ['authorize', '授权端点'],
  ['token', '令牌端点'],
  ['userinfo', '用户信息端点'],
  ['scope', '推荐 Scope'],
  ['discovery', 'OIDC 发现文档'],
  ['jwks', 'JWKS 公钥'],
]

async function saveSession() {
  if (!sessionTTL.value || sessionTTL.value < 1 || sessionTTL.value > 720) {
    ElMessage.warning('会话时长需在 1～720 小时之间')
    return
  }
  sessionSaving.value = true
  try {
    await saveSettings({ session_ttl_hours: sessionTTL.value })
    ElMessage.success('已保存，新登录的会话将使用新的时长')
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    sessionSaving.value = false
  }
}

async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text)
    ElMessage.success('已复制')
  } catch {
    ElMessage.warning('复制失败，请手动选择复制')
  }
}

async function copyCallback() {
  await copyText(feishuCallback.value)
}

async function copyGithubCallback() {
  await copyText(githubCallback.value)
}

async function saveHTTPProxy() {
  httpProxySaving.value = true
  try {
    await saveSettings({
      http_proxy_url: httpProxyURL.value.trim(),
      http_proxy_username: httpProxyUsername.value.trim(),
      http_proxy_password: httpProxyPassword.value,
    })
    if (!httpProxyURL.value.trim()) {
      httpProxyPasswordSet.value = false
    } else if (httpProxyPassword.value) {
      httpProxyPasswordSet.value = true
    }
    httpProxyPassword.value = ''
    ElMessage.success(httpProxyURL.value.trim() ? '已保存' : '已停用 HTTP 代理')
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    httpProxySaving.value = false
  }
}

async function saveHTTPS() {
  httpsSaving.value = true
  try {
    await saveSettings({
      https_enabled: httpsEnabled.value,
      https_port: Number(httpsPort.value),
    })
    ElMessage.success('已保存，重启 home-gate 服务后生效')
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    httpsSaving.value = false
  }
}

async function saveFace() {
  faceSaving.value = true
  try {
    await saveSettings({
      face_login_enabled: faceLoginEnabled.value,
      face_server_url: faceServerURL.value.trim(),
      face_api_token: faceAPIToken.value,
      face_threshold: Number(faceThreshold.value),
      face_margin: Number(faceMargin.value),
    })
    if (faceAPIToken.value) faceTokenSet.value = true
    faceAPIToken.value = ''
    ElMessage.success('已保存')
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    faceSaving.value = false
  }
}

async function saveGithub() {
  githubSaving.value = true
  try {
    await saveSettings({
      github_client_id: githubClientID.value.trim(),
      github_client_secret: githubClientSecret.value,
      github_mode: githubMode.value,
    })
    githubClientSecret.value = ''
    ElMessage.success(githubClientID.value.trim() ? '已保存' : '已停用 GitHub 登录')
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    githubSaving.value = false
  }
}

async function save() {
  saving.value = true
  try {
    await saveSettings({
      feishu_app_id: feishuAppID.value,
      feishu_app_secret: feishuAppSecret.value,
    })
    feishuAppSecret.value = ''
    ElMessage.success('已保存')
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <div>
    <h3 style="margin-top: 0">飞书登录</h3>
    <p class="dim">配置飞书开放平台自建应用的 App ID / App Secret 后，登录页将启用「使用飞书登录」。</p>
    <el-form label-width="100px" style="max-width: 640px">
      <el-form-item label="回调地址">
        <el-input :model-value="feishuCallback" readonly>
          <template #append>
            <el-button @click="copyCallback">复制</el-button>
          </template>
        </el-input>
        <div class="dim" style="line-height: 1.6; margin-top: 4px">
          请将此地址加入飞书开放平台应用的「重定向 URL」白名单（安全设置 → 网页），否则飞书登录会报 redirect_uri 不合法。
        </div>
      </el-form-item>
      <el-form-item label="App ID">
        <el-input v-model="feishuAppID" placeholder="cli_xxxxxxxx" />
      </el-form-item>
      <el-form-item label="App Secret">
        <el-input v-model="feishuAppSecret" type="password" show-password placeholder="留空表示不修改" />
      </el-form-item>
      <el-form-item>
        <el-button type="primary" :loading="saving" @click="save">保存</el-button>
      </el-form-item>
    </el-form>

    <h3>GitHub 登录</h3>
    <p class="dim">
      设备码模式适合局域网 / CLI 场景：用户在自己设备上打开 GitHub 输入代码即可，无需公网回调地址；
      OAuth 回调模式适合门户有公网地址的部署。服务端需能访问 github.com。
    </p>
    <el-form label-width="110px" style="max-width: 720px">
      <el-form-item label="登录模式">
        <el-radio-group v-model="githubMode">
          <el-radio value="device">设备码（CLI / 局域网）</el-radio>
          <el-radio value="oauth">OAuth 回调（需公网）</el-radio>
        </el-radio-group>
      </el-form-item>
      <el-form-item label="Client ID">
        <el-input v-model="githubClientID" placeholder="GitHub OAuth App 的 Client ID，留空停用 GitHub 登录" />
      </el-form-item>
      <el-form-item label="Client Secret">
        <el-input
          v-model="githubClientSecret"
          type="password"
          show-password
          placeholder="OAuth 回调模式必填；设备码模式可留空，留空表示不修改"
        />
      </el-form-item>
      <el-form-item v-if="githubMode === 'oauth'" label="回调地址">
        <el-input :model-value="githubCallback" readonly>
          <template #append>
            <el-button @click="copyGithubCallback">复制</el-button>
          </template>
        </el-input>
        <div class="dim" style="line-height: 1.6; margin-top: 4px">
          请将此地址填入 GitHub OAuth App 的 Authorization callback URL。
        </div>
      </el-form-item>
      <el-form-item>
        <el-button type="primary" :loading="githubSaving" @click="saveGithub">保存</el-button>
      </el-form-item>
    </el-form>
    <p class="dim" style="line-height: 1.7">
      配置步骤：GitHub → Settings → Developer settings → OAuth Apps 新建或编辑应用；
      设备码模式必须在应用设置中勾选 <b>Enable Device Flow</b>，且无需公网回调地址；
      OAuth 回调模式需把上方回调地址加入应用。
    </p>

    <h3>HTTP 代理</h3>
    <p class="dim">
      用于 home-gate 服务端的出站 HTTP 请求（GitHub / 飞书上游登录、版本检查等）。
      浏览器访问门户不经过此代理；代理地址留空并保存即停用。未配置时沿用系统
      <code>HTTP_PROXY</code> / <code>HTTPS_PROXY</code> 环境变量。
    </p>
    <el-form label-width="110px" style="max-width: 720px">
      <el-form-item label="代理地址">
        <el-input v-model="httpProxyURL" placeholder="http://192.168.1.10:7890" />
      </el-form-item>
      <el-form-item label="用户名">
        <el-input v-model="httpProxyUsername" placeholder="可选" />
      </el-form-item>
      <el-form-item label="密码">
        <el-input
          v-model="httpProxyPassword"
          type="password"
          show-password
          :placeholder="httpProxyPasswordSet ? '已保存，留空表示不修改' : '可选'"
        />
      </el-form-item>
      <el-form-item>
        <el-button type="primary" :loading="httpProxySaving" @click="saveHTTPProxy">保存</el-button>
      </el-form-item>
    </el-form>

    <h3>HTTPS</h3>
    <p class="dim">
      开启后，当前 HTTP 地址会自动 301 跳转到 HTTPS；证书由 home-gate 自己在数据目录生成，
      首次访问时浏览器会提示自签名证书，需要手动信任。保存后需重启服务生效。
    </p>
    <el-form label-width="110px" style="max-width: 720px">
      <el-form-item label="启用 HTTPS">
        <el-switch v-model="httpsEnabled" />
      </el-form-item>
      <el-form-item label="HTTPS 端口">
        <el-input-number v-model="httpsPort" :min="1" :max="65535" />
        <span class="dim" style="margin-left: 8px">默认 8443，不能与 HTTP 端口相同</span>
      </el-form-item>
      <el-form-item>
        <el-button type="primary" :loading="httpsSaving" @click="saveHTTPS">保存</el-button>
      </el-form-item>
    </el-form>

    <h3>人脸识别登录</h3>
    <p class="dim">
      对接 face-recognition-server 的对外 API，需在对方系统创建包含 <code>identify</code> 和
      <code>enroll</code> scope 的令牌。开启后登录页显示「刷脸登录」，普通用户可在右上角菜单录入人脸；
      管理员账号禁止刷脸。浏览器摄像头需要 HTTPS。
    </p>
    <el-form label-width="120px" style="max-width: 720px">
      <el-form-item label="启用刷脸登录">
        <el-switch v-model="faceLoginEnabled" />
      </el-form-item>
      <el-form-item label="服务地址">
        <el-input v-model="faceServerURL" placeholder="http://192.168.1.10:8090" />
      </el-form-item>
      <el-form-item label="API Token">
        <el-input
          v-model="faceAPIToken"
          type="password"
          show-password
          :placeholder="faceTokenSet ? '已保存，留空表示不修改' : 'face_...'"
        />
      </el-form-item>
      <el-form-item label="相似度阈值">
        <el-input-number v-model="faceThreshold" :min="0.3" :max="0.9" :step="0.01" />
      </el-form-item>
      <el-form-item label="区分度">
        <el-input-number v-model="faceMargin" :min="0" :max="0.3" :step="0.01" />
        <span class="dim" style="margin-left: 8px">Top1 与 Top2 的最小差距</span>
      </el-form-item>
      <el-form-item>
        <el-button type="primary" :loading="faceSaving" @click="saveFace">保存</el-button>
      </el-form-item>
    </el-form>

    <h3>会话设置</h3>
    <p class="dim">登录会话的有效时长（小时），期间访问会自动续期；默认 24 小时（当天有效），对修改后新登录的会话生效。</p>
    <el-form label-width="100px" style="max-width: 640px">
      <el-form-item label="会话时长">
        <el-input-number v-model="sessionTTL" :min="1" :max="720" />
        <span class="dim" style="margin-left: 8px">小时（1～720）</span>
      </el-form-item>
      <el-form-item>
        <el-button type="primary" :loading="sessionSaving" @click="saveSession">保存</el-button>
      </el-form-item>
    </el-form>

    <h3>版本与更新</h3>
    <p class="dim">
      当前版本 <b>{{ ver ? (ver.version || 'dev') : '…' }}</b>（{{ ver ? `${ver.goos}/${ver.goarch}` : '' }}）。
      从 GitHub Release 检查并升级；容器部署请通过更新镜像升级。
    </p>
    <el-form label-width="100px" style="max-width: 640px">
      <el-form-item label="最新版本">
        <template v-if="updateInfo">
          <el-tag v-if="updateInfo.has_update" type="warning" size="small">
            {{ updateInfo.latest }} 可升级
          </el-tag>
          <el-tag v-else type="success" size="small">已是最新（{{ updateInfo.latest }}）</el-tag>
          <a
            v-if="updateInfo.release_url"
            :href="updateInfo.release_url"
            target="_blank"
            rel="noopener"
            class="dim"
            style="margin-left: 8px"
          >Release 说明</a>
        </template>
        <span v-else class="dim">未检查</span>
      </el-form-item>
      <el-form-item>
        <el-button :loading="checking" @click="doCheckUpdate">检查更新</el-button>
        <el-button
          v-if="updateInfo && updateInfo.has_update && updateInfo.asset && !updateInfo.container"
          type="primary"
          :loading="upgrading"
          @click="doUpgrade"
        >一键升级</el-button>
      </el-form-item>
    </el-form>

    <h3>应用接入端点</h3>
    <p class="dim">接入本门户的应用（家庭影音、下载站等自托管服务）在 OAuth/OIDC 配置中按此填写。支持 OIDC 自动发现的系统只需配置发现文档地址或 issuer；需显式端点的系统填前三项；Scope 一般填推荐值即可（需 refresh_token 时追加 offline_access）。</p>
    <el-form label-width="120px" style="max-width: 640px">
      <el-form-item v-for="[key, label] in endpointLabels" :key="key" :label="label">
        <el-input :model-value="oidcEndpoints[key]" readonly>
          <template #append>
            <el-button @click="copyText(oidcEndpoints[key])">复制</el-button>
          </template>
        </el-input>
      </el-form-item>
    </el-form>
  </div>
</template>
