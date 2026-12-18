<script setup>
import { ref, nextTick, onMounted, onUnmounted } from 'vue'
import { ElMessage } from 'element-plus'
import { Loading } from '@element-plus/icons-vue'
import {
  login, feishuLoginURL, getFeishuEnabled, getVersion,
  getGithubEnabled, githubLoginURL, startGithubDevice, pollGithubDevice,
  getFaceEnabled, faceLogin,
} from '../api'

const props = defineProps({ next: { type: String, default: '/' } })
const emit = defineEmits(['success'])
const username = ref('')
const password = ref('')
const submitting = ref(false)
const feishuEnabled = ref(false)
const githubEnabled = ref(false)
const githubMode = ref('device')
const versionText = ref('')
const githubDlg = ref(false)
const githubFlow = ref(null)
const githubError = ref('')
const faceEnabled = ref(false)
const faceDlg = ref(false)
const faceVideo = ref(null)
const faceError = ref('')
const faceBusy = ref(false)
const faceStarting = ref(false)
let faceStream = null
let githubTimer = null
let githubFlowID = ''
let githubInterval = 5

onMounted(async () => {
  try {
    feishuEnabled.value = await getFeishuEnabled()
  } catch {
    feishuEnabled.value = false
  }
  try {
    const g = await getGithubEnabled()
    githubEnabled.value = g.enabled
    githubMode.value = g.mode
  } catch {
    githubEnabled.value = false
  }
  try {
    faceEnabled.value = await getFaceEnabled()
  } catch {
    faceEnabled.value = false
  }
  try {
    const v = await getVersion()
    versionText.value = v.version || ''
  } catch {
    versionText.value = ''
  }
  if (new URLSearchParams(location.search).get('github_error')) {
    ElMessage.error('GitHub 登录失败，请重试')
  }
})

onUnmounted(() => {
  stopGithubPolling()
  stopFaceCamera()
})

function goFeishu() {
  location.href = feishuLoginURL(props.next)
}

async function goGithub() {
  githubError.value = ''
  if (githubMode.value === 'oauth') {
    location.href = githubLoginURL(props.next)
    return
  }
  try {
    const flow = await startGithubDevice()
    githubFlow.value = flow
    githubFlowID = flow.id
    githubInterval = Math.max(5, Number(flow.interval) || 5)
    githubDlg.value = true
    scheduleGithubPoll()
  } catch (e) {
    ElMessage.error(e.message)
  }
}

function scheduleGithubPoll() {
  clearTimeout(githubTimer)
  githubTimer = setTimeout(pollGithub, githubInterval * 1000)
}

async function pollGithub() {
  if (!githubFlowID) return
  try {
    const res = await pollGithubDevice(githubFlowID)
    if (res.status === 'ok') {
      stopGithubPolling()
      githubDlg.value = false
      emit('success', res.user)
      return
    }
    if (res.status === 'slow_down') {
      githubInterval = Number(res.interval) || (githubInterval + 5)
    } else if (res.interval) {
      githubInterval = Math.max(5, Number(res.interval))
    }
    scheduleGithubPoll()
  } catch (e) {
    githubError.value = e.message
    stopGithubPolling()
  }
}

function stopGithubPolling() {
  clearTimeout(githubTimer)
  githubTimer = null
  githubFlowID = ''
}

async function copyGithubCode() {
  if (!githubFlow.value) return
  try {
    await navigator.clipboard.writeText(githubFlow.value.user_code)
    ElMessage.success('已复制')
  } catch {
    ElMessage.warning('复制失败，请手动选择复制')
  }
}

function openGithubPage() {
  if (githubFlow.value) {
    window.open(githubFlow.value.verification_uri, '_blank', 'noopener')
  }
}

function openFaceLogin() {
  faceError.value = ''
  if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
    ElMessage.error('当前页面不是 HTTPS，浏览器不允许访问摄像头；请使用 HTTPS 访问门户')
    return
  }
  faceDlg.value = true
  nextTick(startFaceCamera)
}

async function startFaceCamera() {
  stopFaceCamera()
  faceStarting.value = true
  faceError.value = ''
  for (let i = 0; i < 20 && !faceVideo.value; i++) {
    await nextTick()
    await new Promise((resolve) => setTimeout(resolve, 50))
  }
  if (!faceVideo.value) {
    faceError.value = '摄像头组件尚未就绪，请重试'
    faceStarting.value = false
    return
  }
  try {
    faceStream = await navigator.mediaDevices.getUserMedia({
      video: { facingMode: 'user', width: { ideal: 640 }, height: { ideal: 480 } },
      audio: false,
    })
    if (faceVideo.value) {
      faceVideo.value.srcObject = faceStream
      await faceVideo.value.play()
    }
  } catch {
    faceError.value = '无法打开摄像头，请检查浏览器权限'
  } finally {
    faceStarting.value = false
  }
}

function stopFaceCamera() {
  if (faceStream) {
    faceStream.getTracks().forEach((track) => track.stop())
    faceStream = null
  }
  if (faceVideo.value) {
    faceVideo.value.srcObject = null
  }
}

function closeFaceDialog() {
  faceDlg.value = false
  stopFaceCamera()
}

async function captureFace() {
  if (!faceVideo.value || !faceVideo.value.videoWidth) {
    faceError.value = '摄像头画面尚未就绪，请稍后重试'
    return
  }
  const canvas = document.createElement('canvas')
  canvas.width = faceVideo.value.videoWidth
  canvas.height = faceVideo.value.videoHeight
  canvas.getContext('2d').drawImage(faceVideo.value, 0, 0)
  const blob = await new Promise((resolve) => canvas.toBlob(resolve, 'image/jpeg', 0.9))
  if (!blob) {
    faceError.value = '无法获取摄像头画面，请重试'
    return
  }
  faceBusy.value = true
  faceError.value = ''
  try {
    const user = await faceLogin(blob)
    closeFaceDialog()
    emit('success', user)
  } catch (e) {
    faceError.value = e.message
  } finally {
    faceBusy.value = false
  }
}

async function submit() {
  if (!username.value || !password.value) {
    ElMessage.warning('请输入用户名和密码')
    return
  }
  submitting.value = true
  try {
    const user = await login(username.value, password.value)
    emit('success', user)
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <div class="login-wrap">
    <a class="login-back" href="/">返回门户</a>
    <el-card class="login-card">
      <div class="login-logo-wrap">
        <img src="/logo.svg" alt="Home Gate logo" class="login-logo" />
      </div>
      <h2 class="login-title">Home Gate</h2>
      <p class="dim" style="margin-top: -8px">统一登录，一次登录访问所有系统</p>
      <template v-if="faceEnabled">
        <el-button type="primary" size="large" style="width: 100%" @click="openFaceLogin">
          刷脸登录
        </el-button>
        <el-divider>或使用账号密码</el-divider>
      </template>
      <el-form @submit.prevent="submit">
        <el-form-item>
          <el-input v-model="username" placeholder="用户名" size="large" @keyup.enter="submit" />
        </el-form-item>
        <el-form-item>
          <el-input v-model="password" type="password" placeholder="密码" size="large" show-password @keyup.enter="submit" />
        </el-form-item>
        <el-button type="primary" size="large" style="width: 100%" :loading="submitting" @click="submit">
          登录
        </el-button>
      </el-form>
      <template v-if="feishuEnabled || githubEnabled">
        <el-divider>或</el-divider>
        <el-button v-if="feishuEnabled" size="large" style="width: 100%" @click="goFeishu">
          使用飞书登录
        </el-button>
        <el-button
          v-if="githubEnabled"
          size="large"
          style="width: 100%; margin-top: 8px"
          @click="goGithub"
        >
          使用 GitHub 登录
        </el-button>
      </template>
    </el-card>
    <div class="login-version dim">home-gate {{ versionText }}</div>

    <el-dialog
      v-model="githubDlg"
      title="使用 GitHub 登录"
      width="440px"
      :close-on-click-modal="false"
      @closed="stopGithubPolling"
    >
      <template v-if="githubFlow">
        <p style="margin-top: 0">
          请打开
          <a :href="githubFlow.verification_uri" target="_blank" rel="noopener">{{ githubFlow.verification_uri }}</a>
          ，输入以下代码完成授权：
        </p>
        <div class="github-code">
          <span class="github-code__value">{{ githubFlow.user_code }}</span>
          <el-button size="small" @click="copyGithubCode">复制</el-button>
        </div>
        <el-alert v-if="githubError" :title="githubError" type="error" :closable="false" show-icon />
        <p v-else class="dim github-wait">
          <el-icon class="is-loading"><Loading /></el-icon>
          等待 GitHub 授权，完成后会自动登录…
        </p>
        <p class="dim">代码约 {{ Math.ceil((githubFlow.expires_in || 900) / 60) }} 分钟内有效，请勿关闭本窗口。</p>
      </template>
      <template #footer>
        <el-button @click="githubDlg = false">取消</el-button>
        <el-button type="primary" @click="openGithubPage">打开 GitHub</el-button>
      </template>
    </el-dialog>

    <el-dialog
      v-model="faceDlg"
      title="刷脸登录"
      width="480px"
      :close-on-click-modal="false"
      @closed="stopFaceCamera"
    >
      <el-alert v-if="faceError" :title="faceError" type="error" :closable="false" show-icon />
      <video ref="faceVideo" class="face-video" autoplay playsinline muted />
      <p v-if="faceStarting" class="dim">正在打开摄像头…</p>
      <p v-else class="dim">
        请正对摄像头，保持光线充足。照片仅用于本次识别，不会保存在 home-gate。
      </p>
      <template #footer>
        <el-button @click="closeFaceDialog">取消</el-button>
        <el-button v-if="faceError" @click="startFaceCamera">重试</el-button>
        <el-button type="primary" :loading="faceBusy" @click="captureFace">拍摄并登录</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.login-wrap {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  background: var(--color-bg-base);
}
.login-back {
  position: fixed;
  top: 20px;
  right: 24px;
  font-size: 13px;
  color: var(--color-text-dim);
  text-decoration: none;
}
.login-back:hover {
  color: var(--color-accent);
}
.login-card {
  width: 380px;
}
.login-title {
  text-align: center;
}
.login-logo-wrap {
  text-align: center;
}
.login-logo {
  width: 56px;
  height: 56px;
}
.login-version {
  position: fixed;
  bottom: 16px;
}
.github-code {
  display: flex;
  align-items: center;
  gap: 12px;
  margin: 6px 0 16px;
}
.github-code__value {
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 26px;
  font-weight: 600;
  letter-spacing: 2px;
  user-select: text;
}
.github-wait {
  display: flex;
  align-items: center;
  gap: 6px;
}
.face-video {
  display: block;
  width: 100%;
  aspect-ratio: 4 / 3;
  margin: 12px 0;
  border-radius: 8px;
  background: #111;
  object-fit: cover;
}
</style>
