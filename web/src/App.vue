<script setup>
import { ref, computed, onMounted } from 'vue'
import { ElMessage } from 'element-plus'
import { ArrowDown } from '@element-plus/icons-vue'
import {
  getMe, logout, changePassword, feishuLoginURL, getFaceEnabled,
} from './api'
import LoginView from './views/LoginView.vue'
import PortalView from './views/PortalView.vue'
import AdminView from './views/AdminView.vue'
import FaceSettingsDialog from './components/FaceSettingsDialog.vue'

const loading = ref(true)
const me = ref(null)
const loginPage = ref(isLoginPath())
const adminTab = ref(false)
const nextURL = ref('/')
const showChangePwd = ref(false)
const showFace = ref(false)
const faceEnabled = ref(false)
const pwdForm = ref({ old_password: '', new_password: '', confirm: '' })

// 登录页独立成 /login 路由（后端 OAuth 未登录跳转也指向这里）；
// 其余路径（尤其是 /）无论是否登录都先进门户，避免把登录设为必选。
function isLoginPath() {
  return location.pathname.replace(/\/+$/, '') === '/login'
}

const isAdmin = computed(() => !!(me.value && me.value.groups || []).includes('admin'))
// 经公网 relay 访问时隐藏管理入口；API 也在 relay 侧被直接封禁。
const canAdmin = computed(() => isAdmin.value && !me.value?.public_relay)

onMounted(async () => {
  const params = new URLSearchParams(location.search)
  nextURL.value = params.get('next') || '/'
  try {
    me.value = await getMe()
  } catch {
    me.value = null
  }
  loading.value = false
  if (me.value && loginPage.value) {
    history.replaceState(null, '', '/')
    loginPage.value = false
  }
  if (me.value && me.value.must_change_password) {
    showChangePwd.value = true
  }
  await refreshFaceEnabled()
})

async function handleLoginSuccess(user) {
  me.value = user
  loginPage.value = false
  await refreshFaceEnabled()
  if (user.must_change_password) {
    history.replaceState(null, '', '/')
    showChangePwd.value = true
    return
  }
  goNext()
}

async function refreshFaceEnabled() {
  faceEnabled.value = false
  if (!me.value || isAdmin.value) return
  try {
    faceEnabled.value = await getFaceEnabled()
  } catch {
    faceEnabled.value = false
  }
}

// 右上角「登录」：带上当前地址，登录后回到原页面
function goLogin() {
  const here = location.pathname + location.search
  const next = here === '/' || here.startsWith('/login') ? '' : `?next=${encodeURIComponent(here)}`
  location.href = `/login${next}`
}

function goNext() {
  const target = nextURL.value
  history.replaceState(null, '', '/')
  if (target !== '/' && target.startsWith('/')) {
    location.href = target
  }
}

function handleUserCommand(cmd) {
  if (cmd === 'change-password') showChangePwd.value = true
  else if (cmd === 'my-face') showFace.value = true
  else if (cmd === 'logout') handleLogout()
}

async function handleLogout() {
  try {
    await logout()
  } catch {
    /* 会话过期也继续跳转 */
  }
  me.value = null
  adminTab.value = false
  faceEnabled.value = false
}

async function handleChangePwd() {
  const f = pwdForm.value
  if (!f.new_password || f.new_password.length < 8) {
    ElMessage.warning('新密码至少 8 位')
    return
  }
  if (f.new_password !== f.confirm) {
    ElMessage.warning('两次输入的新密码不一致')
    return
  }
  try {
    await changePassword(f.old_password, f.new_password)
    ElMessage.success('密码已修改')
    showChangePwd.value = false
    me.value = { ...me.value, must_change_password: false }
    pwdForm.value = { old_password: '', new_password: '', confirm: '' }
    if (nextURL.value !== '/') goNext()
  } catch (e) {
    ElMessage.error(e.message)
  }
}
</script>

<template>
  <div v-if="loading" class="page dim">正在加载…</div>

  <LoginView
    v-else-if="!me && loginPage"
    :next="nextURL"
    @success="handleLoginSuccess"
  />

  <el-container v-else style="min-height: 100vh">
    <el-header class="app-header">
      <div class="app-header__brand">
        <img class="app-header__logo" src="/logo.svg" alt="Home Gate logo" />
        <span class="app-header__title">Home Gate</span>
        <el-button
          v-if="canAdmin"
          :text="true"
          :type="adminTab ? 'primary' : ''"
          @click="adminTab = !adminTab"
        >
          {{ adminTab ? '返回门户' : '管理后台' }}
        </el-button>
      </div>
      <div class="app-header__user">
        <a
          class="gh-link"
          href="https://github.com/linuxsuren/home-gate"
          target="_blank"
          rel="noopener"
          title="GitHub 仓库"
          aria-label="GitHub 仓库"
        >
          <svg class="gh-link__icon" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
            <path d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0 0 16 8c0-4.42-3.58-8-8-8z" />
          </svg>
        </a>
        <el-button v-if="!me" type="primary" @click="goLogin">登录</el-button>
        <el-dropdown v-else @command="handleUserCommand">
          <span class="user-trigger">
            {{ me.name || me.username }}
            <span class="dim user-trigger__groups">{{ (me.groups || []).join('、') || '未分组' }}</span>
            <el-icon><ArrowDown /></el-icon>
          </span>
          <template #dropdown>
            <el-dropdown-menu>
              <el-dropdown-item disabled>
                {{ me.name || me.username }}（{{ (me.groups || []).join('、') || '未分组' }}）
              </el-dropdown-item>
              <el-dropdown-item v-if="faceEnabled && !isAdmin" divided command="my-face">我的人脸</el-dropdown-item>
              <el-dropdown-item :divided="!(faceEnabled && !isAdmin)" command="change-password">修改密码</el-dropdown-item>
              <el-dropdown-item command="logout">退出登录</el-dropdown-item>
            </el-dropdown-menu>
          </template>
        </el-dropdown>
      </div>
    </el-header>
    <el-main>
      <AdminView v-if="adminTab && canAdmin" />
      <PortalView v-else :me="me" />
    </el-main>
  </el-container>

  <el-dialog
    v-if="me"
    v-model="showChangePwd"
    title="修改密码"
    width="420px"
    :close-on-click-modal="!me.must_change_password"
    :show-close="!me.must_change_password"
  >
    <el-alert v-if="me.must_change_password" type="warning" :closable="false" style="margin-bottom: 12px">
      首次登录请先修改初始密码后继续使用。
    </el-alert>
    <el-form label-width="80px">
      <el-form-item label="原密码">
        <el-input v-model="pwdForm.old_password" type="password" show-password placeholder="飞书登录的账号可留空" />
      </el-form-item>
      <el-form-item label="新密码">
        <el-input v-model="pwdForm.new_password" type="password" show-password />
      </el-form-item>
      <el-form-item label="确认新密码">
        <el-input v-model="pwdForm.confirm" type="password" show-password @keyup.enter="handleChangePwd" />
      </el-form-item>
    </el-form>
    <template #footer>
      <el-button type="primary" @click="handleChangePwd">保存</el-button>
    </template>
  </el-dialog>

  <FaceSettingsDialog v-if="me" v-model="showFace" />
</template>

<style scoped>
.app-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  background: var(--color-bg-panel);
  border-bottom: 1px solid var(--color-border-subtle);
}
.app-header__brand {
  display: flex;
  align-items: center;
  gap: 10px;
}
.app-header__logo {
  width: 24px;
  height: 24px;
}
.app-header__title {
  font-size: 16px;
  font-weight: 600;
}
.app-header__user {
  display: flex;
  align-items: center;
}
.gh-link {
  display: inline-flex;
  margin-right: 16px;
  color: var(--color-text-dim);
}
.gh-link:hover {
  color: var(--color-accent);
}
.gh-link__icon {
  width: 18px;
  height: 18px;
}
.user-trigger {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  cursor: pointer;
  outline: none;
  font-size: 14px;
  color: var(--color-text-primary);
}
.user-trigger__groups {
  font-size: 12px;
}
</style>
