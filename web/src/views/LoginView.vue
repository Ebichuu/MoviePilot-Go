<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppIcon from '@/components/AppIcon.vue'
import { ApiError, apiGet, apiPost } from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import { useThemeStore } from '@/stores/theme'
import { useUIStore } from '@/stores/ui'
import { useToastStore } from '@/stores/toast'

interface AuthProvider {
  id: string
  name: string
  type?: string
}

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const theme = useThemeStore()
const ui = useUIStore()
const toast = useToastStore()

const username = ref('admin')
const password = ref('')
const otpCode = ref('')
const needOtp = ref(false)
const passkeyEnabled = ref(false)
const providers = ref<AuthProvider[]>([])
const errorMsg = ref('')
const retrySeconds = ref(0)
const submitting = ref(false)
let countdownTimer: ReturnType<typeof setInterval> | null = null

function startCountdown(secs: number) {
  retrySeconds.value = Math.max(1, secs)
  if (countdownTimer) clearInterval(countdownTimer)
  countdownTimer = setInterval(() => {
    retrySeconds.value -= 1
    if (retrySeconds.value <= 0 && countdownTimer) {
      clearInterval(countdownTimer)
      countdownTimer = null
    }
  }, 1000)
}

async function checkMfaStatus() {
  const name = username.value.trim()
  if (!name) return
  try {
    const resp = await apiGet<{
      success?: boolean
      data?: {
        otp?: { enabled?: boolean }
        passkey?: { enabled?: boolean; count?: number }
      }
    }>(`/mfa/status/${encodeURIComponent(name)}`, undefined, { skipAuth: true, rawEnvelope: true })
    needOtp.value = Boolean(resp?.data?.otp?.enabled ?? resp?.success)
    passkeyEnabled.value = Boolean(resp?.data?.passkey?.enabled)
  } catch {
    // ignore if endpoint unavailable
  }
}

async function onSubmit() {
  if (submitting.value || retrySeconds.value > 0) return
  errorMsg.value = ''
  if (!username.value.trim() || !password.value) {
    errorMsg.value = '请输入用户名和密码'
    return
  }
  submitting.value = true
  try {
    await auth.loginWithPassword(username.value.trim(), password.value, otpCode.value.trim() || undefined)
    toast.show('登录成功')
    const redirect = typeof route.query.redirect === 'string' && route.query.redirect.startsWith('/')
      ? route.query.redirect
      : '/'
    await router.replace(redirect)
  } catch (err) {
    if (err instanceof ApiError) {
      if (err.status === 429) {
        startCountdown(err.retryAfter || 30)
        errorMsg.value = `尝试过于频繁，请 ${retrySeconds.value} 秒后重试`
      } else if (err.mfaRequired || /otp|mfa|两步/i.test(err.message)) {
        needOtp.value = true
        errorMsg.value = '请输入两步验证码（6 位动态码）'
      } else {
        errorMsg.value = err.message || '用户名或密码错误'
      }
    } else {
      errorMsg.value = err instanceof Error ? err.message : '登录失败'
    }
  } finally {
    submitting.value = false
  }
}

function base64UrlToBytes(b64url: string): Uint8Array {
  const pad = '='.repeat((4 - (b64url.length % 4)) % 4)
  const b64 = (b64url + pad).replace(/-/g, '+').replace(/_/g, '/')
  const raw = atob(b64)
  const arr = new Uint8Array(raw.length)
  for (let i = 0; i < raw.length; i++) arr[i] = raw.charCodeAt(i)
  return arr
}

function bytesToBase64Url(buf: ArrayBuffer): string {
  const bytes = new Uint8Array(buf)
  let s = ''
  for (const b of bytes) s += String.fromCharCode(b)
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

async function loginWithPasskey() {
  if (!('credentials' in navigator) || !window.PublicKeyCredential) {
    errorMsg.value = '当前浏览器不支持通行密钥（Passkey）'
    return
  }
  errorMsg.value = ''
  submitting.value = true
  try {
    const start = await apiPost<{
      options?: string | {
        challenge: string
        rpId?: string
        timeout?: number
        userVerification?: UserVerificationRequirement
        allowCredentials?: Array<{ id: string; type: PublicKeyCredentialType; transports?: AuthenticatorTransport[] }>
      }
      transaction_token?: string
    }>('/mfa/passkey/authenticate/start', { username: username.value.trim() }, { skipAuth: true })
    const rawOpts = typeof start?.options === 'string' ? JSON.parse(start.options) : start?.options
    const pk = rawOpts?.publicKey || rawOpts
    if (!pk?.challenge || !start?.transaction_token) throw new Error('通行密钥初始化失败')
    const cred = (await navigator.credentials.get({
      publicKey: {
        challenge: base64UrlToBytes(pk.challenge) as BufferSource,
        rpId: pk.rpId,
        timeout: pk.timeout,
        userVerification: pk.userVerification,
        allowCredentials: (pk.allowCredentials || []).map((c: { id: string; type?: PublicKeyCredentialType; transports?: AuthenticatorTransport[] }) => ({
          id: base64UrlToBytes(c.id) as BufferSource,
          type: c.type || 'public-key',
          transports: c.transports,
        })),
      },
    })) as PublicKeyCredential | null
    if (!cred) throw new Error('已取消通行密钥验证')
    const resp = cred.response as AuthenticatorAssertionResponse
    const finish = await apiPost<{ access_token?: string }>(
      '/mfa/passkey/authenticate/finish',
      {
        transaction_token: start.transaction_token,
        credential: {
          id: cred.id,
          rawId: bytesToBase64Url(cred.rawId),
          type: cred.type,
          response: {
            authenticatorData: bytesToBase64Url(resp.authenticatorData),
            clientDataJSON: bytesToBase64Url(resp.clientDataJSON),
            signature: bytesToBase64Url(resp.signature),
            userHandle: resp.userHandle ? bytesToBase64Url(resp.userHandle) : null,
          },
        },
      },
      { skipAuth: true, rawEnvelope: true },
    )
    if (!finish?.access_token) throw new Error('通行密钥验证失败')
    auth.setSession(finish.access_token)
    await auth.fetchCurrentUser()
    await router.replace('/')
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : '通行密钥登录失败'
  } finally {
    submitting.value = false
  }
}

onMounted(async () => {
  await ui.loadUIMeta()
  try {
    const list = await apiGet<AuthProvider[]>('/auth/providers', undefined, { skipAuth: true })
    if (Array.isArray(list)) providers.value = list
  } catch {
    // ignore
  }
})

onBeforeUnmount(() => {
  if (countdownTimer) clearInterval(countdownTimer)
})
</script>

<template>
  <div class="login-page">
    <div class="login-card panel">
      <div class="between login-head">
        <div class="row">
          <svg viewBox="0 0 32 32" aria-hidden="true" fill="currentColor" class="brand-mark">
            <path d="M1 24 8 5l8 10L28 3l-6 24-6-6 6-10-11 13 1-7-4-5-2 12Z" />
          </svg>
          <div>
            <h1>MoviePilot</h1>
            <small>今日入库 · {{ ui.meta.version }}</small>
          </div>
        </div>
        <button
          type="button"
          class="icon"
          :title="theme.isLight ? '切换到深色' : '切换到浅色'"
          :aria-label="theme.isLight ? '切换到深色' : '切换到浅色'"
          @click="theme.toggle()"
        >
          <AppIcon :name="theme.isLight ? 'moon' : 'sun'" />
        </button>
      </div>

      <form class="col" @submit.prevent="onSubmit">
        <div class="field">
          <label for="login-user">用户名</label>
          <input
            id="login-user"
            v-model="username"
            type="text"
            autocomplete="username"
            placeholder="admin"
            @blur="checkMfaStatus"
          />
        </div>

        <div class="field">
          <label for="login-pass">密码</label>
          <input
            id="login-pass"
            v-model="password"
            type="password"
            autocomplete="current-password"
            placeholder="输入登录密码"
          />
        </div>

        <div v-if="needOtp" class="field">
          <label for="login-otp">两步验证码（TOTP）</label>
          <input
            id="login-otp"
            v-model="otpCode"
            type="text"
            inputmode="numeric"
            autocomplete="one-time-code"
            placeholder="6 位动态验证码"
            maxlength="6"
          />
        </div>

        <p v-if="errorMsg" class="bad login-err" role="alert">{{ errorMsg }}</p>

        <button type="submit" class="primary wide-btn" :disabled="submitting || retrySeconds > 0">
          {{
            retrySeconds > 0
              ? `请等待 ${retrySeconds} 秒`
              : submitting
                ? '正在登录…'
                : '登录'
          }}
        </button>

        <button
          v-if="passkeyEnabled"
          type="button"
          class="btn wide-btn"
          :disabled="submitting"
          @click="loginWithPasskey"
        >
          <AppIcon name="key" />
          使用通行密钥登录
        </button>

        <div v-if="providers.length > 0" class="col sso-box">
          <small>或使用单点登录</small>
          <div class="row wrap">
            <a
              v-for="p in providers"
              :key="p.id"
              :href="`/api/v1/auth/sso/${encodeURIComponent(p.id)}/authorize`"
              class="btn"
            >
              {{ p.name }}
            </a>
          </div>
        </div>
      </form>

      <div v-if="ui.meta.legacy_available" class="login-foot">
        <a href="/ui/switch?mode=legacy&redirect=/" class="link">
          切换到官方 V2 经典界面
          <AppIcon name="right" />
        </a>
      </div>
    </div>
  </div>
</template>

<style scoped>
.login-page {
  min-height: 100dvh;
  display: grid;
  place-items: center;
  padding: 20px;
  background-image: radial-gradient(
    ellipse 70% 420px at 50% 0,
    rgba(245, 179, 86, 0.13),
    transparent 75%
  );
}
:root.light .login-page {
  background-image: none;
}
.login-card {
  width: min(410px, 100%);
  padding: 28px 26px 24px;
}
.login-head {
  margin-bottom: 22px;
}
.brand-mark {
  width: 34px;
  height: 34px;
  color: var(--brand);
}
.wide-btn {
  width: 100%;
  min-height: 40px;
}
.login-err {
  font-size: 13px;
  background: var(--alert);
  padding: 8px 12px;
  border-radius: 9px;
}
.sso-box {
  margin-top: 6px;
  padding-top: 12px;
  border-top: 1px solid var(--line);
}
.login-foot {
  margin-top: 20px;
  padding-top: 16px;
  border-top: 1px solid var(--line);
  display: flex;
  justify-content: center;
}
</style>
