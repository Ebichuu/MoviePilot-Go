import { defineStore } from 'pinia'
import { ref, computed } from 'vue'
import { apiGet, apiPost, getToken, setToken, USER_STORAGE_KEY } from '@/api/client'

export interface CurrentUser {
  id: number
  name: string
  nickname?: string
  email?: string
  is_active: boolean
  is_superuser: boolean
  is_otp?: boolean
  permissions?: Record<string, unknown>
  settings?: { nickname?: string; [key: string]: unknown }
  avatar?: string
}

export const useAuthStore = defineStore('auth', () => {
  const token = ref<string>(getToken())
  const user = ref<CurrentUser | null>(loadStoredUser())
  const loading = ref(false)

  const isAuthenticated = computed(() => Boolean(token.value))
  const isSuperuser = computed(() => Boolean(user.value?.is_superuser))

  function loadStoredUser(): CurrentUser | null {
    try {
      const raw = localStorage.getItem(USER_STORAGE_KEY)
      return raw ? (JSON.parse(raw) as CurrentUser) : null
    } catch {
      return null
    }
  }

  function persistUser(u: CurrentUser | null) {
    user.value = u
    try {
      if (u) localStorage.setItem(USER_STORAGE_KEY, JSON.stringify(u))
      else localStorage.removeItem(USER_STORAGE_KEY)
    } catch {
      // ignore
    }
  }

  function setSession(accessToken: string, userInfo?: CurrentUser | null) {
    token.value = accessToken
    setToken(accessToken)
    if (userInfo !== undefined) {
      persistUser(userInfo)
    }
  }

  async function loginWithPassword(username: string, password: string, otpCode?: string) {
    loading.value = true
    try {
      const form = new URLSearchParams()
      form.set('username', username)
      form.set('password', password)
      if (otpCode) {
        form.set('otp_password', otpCode)
      }
      const res = await apiPost<{
        access_token: string
        user_id?: number
        user_name?: string
        super_user?: boolean
        avatar?: string
      }>('/login/access-token', form, { skipAuth: true, rawEnvelope: true })

      if (!res?.access_token) {
        throw new Error('登录返回异常：缺少访问令牌')
      }
      setSession(res.access_token)
      await fetchCurrentUser()
    } finally {
      loading.value = false
    }
  }

  async function fetchCurrentUser(): Promise<CurrentUser | null> {
    if (!token.value) return null
    try {
      const u = await apiGet<CurrentUser>('/user/current')
      persistUser(u)
      return u
    } catch {
      return user.value
    }
  }

  function logout() {
    token.value = ''
    setToken('')
    persistUser(null)
  }

  return {
    token,
    user,
    loading,
    isAuthenticated,
    isSuperuser,
    setSession,
    loginWithPassword,
    fetchCurrentUser,
    logout,
  }
})
