<script setup>
import { ref, onMounted, onUnmounted } from 'vue'
import { ElMessage } from 'element-plus'
import { Loading } from '@element-plus/icons-vue'
import {
  login, feishuLoginURL, getFeishuEnabled, getVersion,
  getGithubEnabled, githubLoginURL, startGithubDevice, pollGithubDevice,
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
    const v = await getVersion()
    versionText.value = v.version || ''
  } catch {
    versionText.value = ''
  }
  if (new URLSearchParams(location.search).get('github_error')) {
    ElMessage.error('GitHub 登录失败，请重试')
  }
})

onUnmounted(stopGithubPolling)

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
</style>
