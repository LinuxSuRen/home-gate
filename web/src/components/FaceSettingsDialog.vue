<script setup>
import { ref, watch, nextTick, onUnmounted } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { getFaceStatus, enrollFace, deleteFace } from '../api'

const props = defineProps({ modelValue: { type: Boolean, default: false } })
const emit = defineEmits(['update:modelValue'])

const loading = ref(false)
const busy = ref(false)
const error = ref('')
const status = ref(null)
const captures = ref([])
const video = ref(null)
let stream = null

watch(
  () => props.modelValue,
  (open) => {
    if (open) {
      reset()
      loadStatus()
    } else {
      stopCamera()
    }
  },
)

onUnmounted(stopCamera)

function reset() {
  error.value = ''
  captures.value = []
  status.value = null
  stopCamera()
}

async function loadStatus() {
  loading.value = true
  try {
    status.value = await getFaceStatus()
    if (!status.value.enabled) {
      error.value = '人脸登录未启用，请联系管理员'
    } else if (!status.value.allowed) {
      error.value = '管理员账号不支持人脸登录'
    } else {
      loading.value = false
      await nextTick()
      await startCamera()
    }
  } catch (e) {
    error.value = e.message
  } finally {
    loading.value = false
  }
}

async function startCamera() {
  stopCamera()
  for (let i = 0; i < 20 && !video.value; i++) {
    await nextTick()
    await new Promise((resolve) => setTimeout(resolve, 50))
  }
  if (!video.value) {
    error.value = '摄像头组件尚未就绪，请重试'
    return
  }
  if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
    error.value = '当前页面不是 HTTPS，浏览器不允许访问摄像头'
    return
  }
  try {
    stream = await navigator.mediaDevices.getUserMedia({
      video: { facingMode: 'user', width: { ideal: 640 }, height: { ideal: 480 } },
      audio: false,
    })
    if (video.value) {
      video.value.srcObject = stream
      await video.value.play()
    }
  } catch {
    error.value = '无法打开摄像头，请检查浏览器权限'
  }
}

function stopCamera() {
  if (stream) {
    stream.getTracks().forEach((track) => track.stop())
    stream = null
  }
  if (video.value) {
    video.value.srcObject = null
  }
}

async function capture() {
  if (!video.value || !video.value.videoWidth) {
    error.value = '摄像头画面尚未就绪，请稍后重试'
    return
  }
  const canvas = document.createElement('canvas')
  canvas.width = video.value.videoWidth
  canvas.height = video.value.videoHeight
  canvas.getContext('2d').drawImage(video.value, 0, 0)
  const blob = await new Promise((resolve) => canvas.toBlob(resolve, 'image/jpeg', 0.9))
  if (!blob) {
    error.value = '无法获取摄像头画面，请重试'
    return
  }
  captures.value.push(blob)
  if (captures.value.length >= 3) {
    stopCamera()
  }
}

async function save() {
  if (!captures.value.length) {
    error.value = '请先采集至少一张人脸照片'
    return
  }
  busy.value = true
  error.value = ''
  try {
    await enrollFace(captures.value)
    ElMessage.success('人脸已录入')
    captures.value = []
    stopCamera()
    await loadStatus()
  } catch (e) {
    error.value = e.message
  } finally {
    busy.value = false
  }
}

async function remove() {
  try {
    await ElMessageBox.confirm('确定移除已录入的人脸？移除后将无法刷脸登录。', '移除人脸', {
      type: 'warning',
    })
  } catch {
    return
  }
  busy.value = true
  try {
    await deleteFace()
    ElMessage.success('已移除人脸')
    captures.value = []
    await loadStatus()
  } catch (e) {
    error.value = e.message
  } finally {
    busy.value = false
  }
}

function close() {
  emit('update:modelValue', false)
}
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    title="我的人脸"
    width="480px"
    :close-on-click-modal="false"
    @closed="stopCamera"
    @update:model-value="close"
  >
    <el-alert v-if="error" :title="error" type="error" :closable="false" show-icon />
    <p v-if="loading" class="dim">正在加载…</p>
    <template v-else-if="status && status.enabled && status.allowed">
      <p>
        当前状态：
        <el-tag v-if="status.enrolled" type="success" size="small">已录入 {{ status.sample_count }} 张</el-tag>
        <el-tag v-else type="info" size="small">未录入</el-tag>
      </p>
      <video ref="video" class="face-video" autoplay playsinline muted />
      <p class="dim">
        正对摄像头，保持光线充足。建议采集 3 张（{{ captures.length }}/3）；照片会发送到人脸服务保存，home-gate 不保存图片。
      </p>
      <el-button :disabled="busy || captures.length >= 3" @click="capture">采集一张</el-button>
    </template>
    <template #footer>
      <el-button @click="close">关闭</el-button>
      <el-button
        v-if="status && status.enabled && status.allowed && status.enrolled"
        type="danger"
        :loading="busy"
        @click="remove"
      >移除人脸</el-button>
      <el-button
        v-if="status && status.enabled && status.allowed"
        type="primary"
        :loading="busy"
        :disabled="!captures.length"
        @click="save"
      >保存人脸</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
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
