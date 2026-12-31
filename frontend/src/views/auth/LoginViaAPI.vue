<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { client } from '@/main.ts'
import { useRoute, useRouter } from 'vue-router'
import { useCurrentUserStore } from '@/stores/current-user.ts'

const currentUserStore = useCurrentUserStore()
const route = useRoute()
const router = useRouter()

const failed = ref(false)

onMounted(async () => {
  // remember=1 is added by the server when "Remember me" was ticked before signing in with a provider
  const remember = route.query.remember === '1'
  const code = route.query.code as string | undefined
  // Take the code out of the address right away, so it isn't left in browser history
  router.replace({ name: 'auth' })
  if (code) {
    try {
      // A provider sign-in sends a single-use code; trade it for the session key
      const res = (await client.post('/api/v2/auth/exchange', { code })).data
      currentUserStore.useApiKey(res.key, remember)
    } catch {
      failed.value = true
      return
    }
  } else if (route.query.key) {
    // Older links and other apps can still pass a key directly
    currentUserStore.useApiKey(route.query.key as string, remember)
  }
  await currentUserStore.fetchUser()
  router.replace({ name: 'home-page' })
})
</script>
<template>
  <div>
    <h1 v-if="!failed">{{ $t('views.loginViaApi.loggingIn') }}</h1>
    <p v-else role="alert">{{ $t('views.loginViaApi.codeExpired') }}</p>
  </div>
</template>
