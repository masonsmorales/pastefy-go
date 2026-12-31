<script setup lang="ts">
import Message from 'primevue/message'
defineProps<{
  error: { response: { data: { exception: string } } }
}>()
</script>
<template>
  <Message severity="error">
    <!-- Signed-out visitors on a server that requires sign-in get a readable message instead of the exception name -->
    <div v-if="error?.response?.data?.exception === 'AuthenticationException'">
      {{ $t('paste.loginReadRequired') }}
    </div>
    <div v-else>{{ error?.response?.data?.exception }}</div>
  </Message>
</template>
