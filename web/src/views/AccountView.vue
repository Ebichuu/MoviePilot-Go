<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import QRCode from 'qrcode'
import AppShell from '@/layouts/AppShell.vue'
import AppIcon from '@/components/AppIcon.vue'
import AppDialog from '@/components/AppDialog.vue'
import { apiDelete, apiGet, apiPost, apiPut } from '@/api/client'
import { useAuthStore, type CurrentUser } from '@/stores/auth'
import { useToastStore } from '@/stores/toast'

interface PasskeyItem {
  id: string
  name: string
  created_at?: string
}

const router = useRouter()
const auth = useAuthStore()
const toast = useToastStore()

// 资料与修改密码
const nickname = ref('')
const email = ref('')
const currentPassword = ref('')
const newPassword = ref('')
const confirmPassword = ref('')

// 两步验证 (TOTP)
const otpEnabled = ref(false)
const otpSetupOpen = ref(false)
const otpSecret = ref('')
const otpQrDataUrl = ref('')
const otpCode = ref('')

// 通行密钥 (Passkey)
const passkeys = ref<PasskeyItem[]>([])

// 管理员用户管理
const users = ref<CurrentUser[]>([])
const newUserOpen = ref(false)
const newUserForm = ref({ name: '', password: '', is_superuser: false })

// 退出登录确认（红按钮）
const logoutOpen = ref(false)

async function loadAccount() {
  const me = await auth.fetchCurrentUser()
  if (me) {
    nickname.value = me.nickname || me.settings?.nickname || me.name
    email.value = me.email || ''
    otpEnabled.value = Boolean(me.is_otp)
  }
  try {
    const pk = await apiGet<PasskeyItem[]>('/mfa/passkey/list')
    passkeys.value = Array.isArray(pk) ? pk : []
  } catch {
    passkeys.value = []
  }
  if (auth.isSuperuser) {
    try {
      const list = await apiGet<CurrentUser[]>('/user')
      users.value = Array.isArray(list) ? list : []
    } catch {
      users.value = []
    }
  }
}

async function saveProfile() {
  try {
    await apiPut('/user/me', { nickname: nickname.value.trim(), email: email.value.trim() })
    toast.show('个人资料已保存')
    await auth.fetchCurrentUser()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '保存资料失败')
  }
}

async function submitPasswordChange() {
  if (!currentPassword.value || !newPassword.value) {
    toast.show('请填写当前密码和新密码')
    return
  }
  if (newPassword.value.length < 6) {
    toast.show('新密码长度至少 6 位')
    return
  }
  if (newPassword.value !== confirmPassword.value) {
    toast.show('两次输入的新密码不一致')
    return
  }
  try {
    await apiPost('/user/me/password', {
      current_password: currentPassword.value,
      new_password: newPassword.value,
    })
    toast.show('密码修改成功')
    currentPassword.value = ''
    newPassword.value = ''
    confirmPassword.value = ''
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '修改密码失败')
  }
}

async function startOtpSetup() {
  try {
    const res = await apiPost<{ secret?: string; uri?: string; otp_uri?: string }>('/mfa/otp/generate')
    otpSecret.value = res?.secret || ''
    const uri = res?.uri || res?.otp_uri || ''
    otpQrDataUrl.value = uri ? await QRCode.toDataURL(uri, { width: 180, margin: 1 }) : ''
    otpCode.value = ''
    otpSetupOpen.value = true
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '初始化两步验证失败')
  }
}

async function verifyOtp() {
  try {
    await apiPost('/mfa/otp/verify', { secret: otpSecret.value, otp: otpCode.value.trim() })
    otpEnabled.value = true
    otpSetupOpen.value = false
    toast.show('两步验证已开启')
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '验证码校验失败')
  }
}

async function disableOtp() {
  try {
    await apiPost('/mfa/otp/disable', {})
    otpEnabled.value = false
    toast.show('已关闭两步验证')
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '关闭失败')
  }
}

async function deletePasskey(pk: PasskeyItem) {
  try {
    await apiPost('/mfa/passkey/delete', { id: pk.id })
    toast.show('已移除通行密钥')
    await loadAccount()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '移除失败')
  }
}

async function createUser() {
  if (!newUserForm.value.name.trim() || newUserForm.value.password.length < 6) {
    toast.show('用户名不能为空，且密码至少 6 位')
    return
  }
  try {
    await apiPost('/user', {
      name: newUserForm.value.name.trim(),
      password: newUserForm.value.password,
      is_superuser: newUserForm.value.is_superuser,
      is_active: true,
    })
    toast.show(`已创建用户：${newUserForm.value.name}`)
    newUserOpen.value = false
    newUserForm.value = { name: '', password: '', is_superuser: false }
    await loadAccount()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '创建用户失败')
  }
}

async function deleteUser(u: CurrentUser) {
  try {
    await apiDelete(`/user/id/${u.id}`)
    toast.show(`已删除用户：${u.name}`)
    await loadAccount()
  } catch (err) {
    toast.show(err instanceof Error ? err.message : '删除用户失败')
  }
}

function confirmLogout() {
  auth.logout()
  logoutOpen.value = false
  router.replace('/login')
}

onMounted(loadAccount)
</script>

<template>
  <AppShell title="账号">
    <!-- 严格遵循定稿第 7 节第 2 条：只展示资料、密码、两步验证、通行密钥、用户管理，不展示下一期项 -->
    <div class="acc-grid">
      <section class="panel pad-box col">
        <div class="between">
          <div>
            <h2>个人资料</h2>
            <small>{{ auth.user?.name }} · {{ auth.isSuperuser ? '超级管理员' : '普通用户' }}</small>
          </div>
          <button type="button" class="btn danger" @click="logoutOpen = true">
            <AppIcon name="logout" :size="15" />
            退出登录
          </button>
        </div>

        <form class="col" @submit.prevent="saveProfile">
          <div class="field">
            <label for="acc-nick">昵称</label>
            <input id="acc-nick" v-model="nickname" placeholder="显示名称" />
          </div>
          <div class="field">
            <label for="acc-email">邮箱（可选）</label>
            <input id="acc-email" v-model="email" type="email" placeholder="user@example.com" />
          </div>
          <div>
            <button type="submit" class="primary">保存资料</button>
          </div>
        </form>
      </section>

      <section class="panel pad-box col">
        <h2>修改密码</h2>
        <form class="col" @submit.prevent="submitPasswordChange">
          <div class="field">
            <label for="pw-cur">当前密码</label>
            <input id="pw-cur" v-model="currentPassword" type="password" autocomplete="current-password" />
          </div>
          <div class="field">
            <label for="pw-new">新密码（至少 6 位）</label>
            <input id="pw-new" v-model="newPassword" type="password" autocomplete="new-password" />
          </div>
          <div class="field">
            <label for="pw-cf">确认新密码</label>
            <input id="pw-cf" v-model="confirmPassword" type="password" autocomplete="new-password" />
          </div>
          <div>
            <button type="submit" class="primary">更新密码</button>
          </div>
        </form>
      </section>

      <section class="panel pad-box col">
        <div class="between">
          <div>
            <h3>两步验证（TOTP）</h3>
            <small>登录时校验身份验证器 6 位动态码</small>
          </div>
          <span class="tag" :class="otpEnabled ? 'ok' : 'sub'">{{ otpEnabled ? '已开启' : '未开启' }}</span>
        </div>
        <div>
          <button v-if="!otpEnabled" type="button" class="primary" @click="startOtpSetup">开启两步验证</button>
          <button v-else type="button" class="btn danger" @click="disableOtp">停用两步验证</button>
        </div>

        <hr style="border: 0; border-top: 1px solid var(--line)" />

        <div class="between">
          <div>
            <h3>通行密钥（Passkey）</h3>
            <small>使用系统生物识别或安全密钥免密登录</small>
          </div>
        </div>
        <div v-if="passkeys.length === 0" class="sub">尚未绑定通行密钥。</div>
        <div v-for="pk in passkeys" :key="pk.id" class="line">
          <span class="grow">
            <b>{{ pk.name || 'Passkey' }}</b>
            <small v-if="pk.created_at">{{ pk.created_at }}</small>
          </span>
          <button type="button" class="btn danger" @click="deletePasskey(pk)">解绑</button>
        </div>
      </section>

      <!-- 管理员用户管理 -->
      <section v-if="auth.isSuperuser" class="panel pad-box col">
        <div class="between">
          <h3>用户管理 ({{ users.length }})</h3>
          <button type="button" class="primary" @click="newUserOpen = true">
            <AppIcon name="plus" :size="15" />
            添加用户
          </button>
        </div>
        <div v-for="u in users" :key="u.id" class="line">
          <span class="grow">
            <b>{{ u.name }}</b>
            <small>{{ u.is_superuser ? '超级管理员' : '普通用户' }} · {{ u.is_active ? '正常' : '停用' }}</small>
          </span>
          <button
            v-if="u.name !== auth.user?.name"
            type="button"
            class="btn danger"
            @click="deleteUser(u)"
          >
            删除
          </button>
        </div>
      </section>
    </div>

    <!-- TOTP 绑定弹窗 -->
    <AppDialog :open="otpSetupOpen" title="开启两步验证" @close="otpSetupOpen = false">
      <div class="col" style="align-items: center">
        <img v-if="otpQrDataUrl" :src="otpQrDataUrl" alt="TOTP 二维码" width="180" height="180" />
        <small v-if="otpSecret" class="mono">密钥：{{ otpSecret }}</small>
        <div class="field" style="width: 100%">
          <label for="otp-v">输入 6 位验证码确认绑定</label>
          <input id="otp-v" v-model="otpCode" maxlength="6" inputmode="numeric" placeholder="000000" />
        </div>
        <div class="between" style="width: 100%; margin-top: 8px">
          <button type="button" class="btn" @click="otpSetupOpen = false">取消</button>
          <button type="button" class="primary" @click="verifyOtp">确认开启</button>
        </div>
      </div>
    </AppDialog>

    <!-- 新建用户弹窗 -->
    <AppDialog :open="newUserOpen" title="添加用户" @close="newUserOpen = false">
      <form class="col" @submit.prevent="createUser">
        <div class="field">
          <label for="nu-name">用户名</label>
          <input id="nu-name" v-model="newUserForm.name" required />
        </div>
        <div class="field">
          <label for="nu-pass">初始密码（至少 6 位）</label>
          <input id="nu-pass" v-model="newUserForm.password" type="password" required />
        </div>
        <label class="check">
          <input v-model="newUserForm.is_superuser" type="checkbox" />
          授予超级管理员权限
        </label>
        <div class="between" style="margin-top: 8px">
          <button type="button" class="btn" @click="newUserOpen = false">取消</button>
          <button type="submit" class="primary">创建用户</button>
        </div>
      </form>
    </AppDialog>

    <!-- 退出登录确认弹窗 -->
    <AppDialog :open="logoutOpen" title="退出登录" @close="logoutOpen = false">
      <p style="color: var(--sub); margin-bottom: 16px">确定退出当前账号吗？</p>
      <div class="between">
        <button type="button" class="btn" @click="logoutOpen = false">取消</button>
        <button type="button" class="btn danger" @click="confirmLogout">确认退出</button>
      </div>
    </AppDialog>
  </AppShell>
</template>

<style scoped>
.acc-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 18px;
  align-items: start;
}
.pad-box { padding: 20px 22px; }
@media (max-width: 900px) {
  .acc-grid { grid-template-columns: 1fr; }
}
</style>
