<script setup>
import { ref, onMounted } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { getRoutes, createRoute, updateRoute, deleteRoute, getClients } from '../api'

const routes = ref([])
const clients = ref([])
const loading = ref(true)
const showDlg = ref(false)
const editing = ref(null)
const form = ref({ host: '', path: '', target: '', client_id: '', remark: '', active: true })

async function loadAll() {
  loading.value = true
  try {
    const [rs, cs] = await Promise.all([getRoutes(), getClients()])
    routes.value = rs || []
    clients.value = cs || []
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    loading.value = false
  }
}
onMounted(loadAll)

function openCreate() {
  editing.value = null
  form.value = { host: '', path: '', target: '', client_id: '', remark: '', active: true }
  showDlg.value = true
}

function openEdit(r) {
  editing.value = r
  form.value = {
    host: r.host || '', path: r.path || '', target: r.target || '', client_id: r.client_id || '',
    remark: r.remark || '', active: r.active !== false,
  }
  showDlg.value = true
}

async function save() {
  if (!form.value.host || !form.value.target) {
    ElMessage.warning('域名与上游地址必填')
    return
  }
  try {
    if (editing.value) {
      await updateRoute(editing.value.id, form.value)
    } else {
      await createRoute(form.value)
    }
    ElMessage.success('已保存（最多 25 秒后由隧道同步到公网网关）')
    showDlg.value = false
    await loadAll()
  } catch (e) {
    ElMessage.error(e.message)
  }
}

async function handleRemove(r) {
  try {
    await ElMessageBox.confirm(`确定删除路由「${r.host}${r.path || ''}」？该地址将立即无法从外网访问。`, '删除路由', { type: 'warning' })
  } catch {
    return
  }
  try {
    await deleteRoute(r.id)
    ElMessage.success('已删除（最多 25 秒后生效）')
    await loadAll()
  } catch (e) {
    ElMessage.error(e.message)
  }
}
</script>

<template>
  <div>
    <div style="display: flex; justify-content: space-between; margin-bottom: 12px">
      <span class="dim">对外域名 + 路径前缀 → 家庭内网上游；target 填 self 表示门户自身。路径前缀会从请求中去掉。</span>
      <el-button type="primary" @click="openCreate">新建路由</el-button>
    </div>
    <el-table v-loading="loading" :data="routes">
      <el-table-column label="对外地址" min-width="230" show-overflow-tooltip>
        <template #default="{ row }">
          <code>{{ row.host }}{{ row.path || '' }}</code>
        </template>
      </el-table-column>
      <el-table-column prop="target" label="内网上游" min-width="240" show-overflow-tooltip />
      <el-table-column prop="client_id" label="关联客户端" min-width="140" show-overflow-tooltip />
      <el-table-column prop="remark" label="备注" min-width="140" show-overflow-tooltip />
      <el-table-column label="状态" width="80">
        <template #default="{ row }">
          <el-tag :type="row.active ? 'success' : 'danger'" size="small">{{ row.active ? '启用' : '停用' }}</el-tag>
        </template>
      </el-table-column>
      <el-table-column label="操作" width="160" fixed="right">
        <template #default="{ row }">
          <el-button size="small" @click="openEdit(row)">编辑</el-button>
          <el-button size="small" type="danger" @click="handleRemove(row)">删除</el-button>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog v-model="showDlg" :title="editing ? `编辑路由 ${editing.host}` : '新建代理路由'" width="560px">
      <el-form label-width="100px">
        <el-form-item label="对外域名">
          <el-input v-model="form.host" placeholder="115.190.122.223:7990（不含协议）" />
        </el-form-item>
        <el-form-item label="路径前缀">
          <el-input v-model="form.path" placeholder="/media；留空表示根路径（匹配所有路径）" />
        </el-form-item>
        <el-form-item label="内网上游">
          <el-input v-model="form.target" placeholder="self 或 http://192.168.1.10:8096" />
        </el-form-item>
        <el-form-item label="关联客户端">
          <el-select v-model="form.client_id" clearable filterable placeholder="可选：接入了 SSO 的 OIDC 客户端">
            <el-option v-for="c in clients" :key="c.client_id" :label="c.name || c.client_id" :value="c.client_id" />
          </el-select>
        </el-form-item>
        <el-form-item label="备注"><el-input v-model="form.remark" /></el-form-item>
        <el-form-item label="状态"><el-switch v-model="form.active" /></el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="showDlg = false">取消</el-button>
        <el-button type="primary" @click="save">保存</el-button>
      </template>
    </el-dialog>
  </div>
</template>
