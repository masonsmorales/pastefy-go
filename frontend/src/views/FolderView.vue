<script setup lang="ts">
import PasteList from '@/components/lists/PasteList.vue'
import Button from 'primevue/button'
import FolderList from '@/components/lists/FolderList.vue'
import { useAsyncState, useTitle } from '@vueuse/core'
import type { Folder } from '@/types/folder.ts'
import { client, eventBus } from '@/main.ts'
import { useRoute } from 'vue-router'
import ErrorContainer from '@/components/ErrorContainer.vue'
import LoadingContainer from '@/components/LoadingContainer.vue'
import { useConfirm } from 'primevue/useconfirm'
import router from '@/router'
import { useTranslation } from 'i18next-vue'
import { useToast } from 'primevue/usetoast'
import { useCurrentUserStore } from '@/stores/current-user.ts'
import { computed } from 'vue'

useTitle(`Folder | Pastefy`)

const route = useRoute()

const {
  isLoading,
  state: folder,
  error,
} = useAsyncState(async () => {
  const folder = (
    await client.get(`/api/v2/folder/${route.params.folder}` as string, {
      params: {
        shorten_content: 'true',
      },
    })
  ).data as Folder

  useTitle(`${folder.name} | Pastefy`)
  eventBus.emit('pageLoaded', 'folder')
  return folder
}, undefined)

const confirm = useConfirm()
const { t } = useTranslation()
const currentUser = useCurrentUserStore()
const toast = useToast()

type DeleteSummary = { deleted_pastes: number; kept_pastes: number; subfolders: number }

// Says what deleting will do: the owner's pastes in the folder (and its subfolders) are deleted,
// pastes by other people that an admin filed here are taken out and kept
const deleteMessage = (summary?: DeleteSummary) => {
  const name = folder.value?.name || ''
  // Without the counts, still warn that the owner's pastes go with the folder
  if (!summary)
    return `${t('folder.deleteConfirmNamed', { name })} ${t('folder.deleteCountsUnknown')}`
  const mine = folder.value?.user_id && folder.value.user_id === currentUser.user?.id
  const parts = [t('folder.deleteConfirmNamed', { name })]
  if (summary.subfolders) parts.push(t('folder.deleteSubfolders', { count: summary.subfolders }))
  if (summary.deleted_pastes)
    parts.push(
      t(mine ? 'folder.deleteOwnPastes' : 'folder.deleteOwnerPastes', {
        count: summary.deleted_pastes,
      }),
    )
  if (summary.kept_pastes) parts.push(t('folder.deleteKeptPastes', { count: summary.kept_pastes }))
  if (!summary.deleted_pastes && !summary.kept_pastes) parts.push(t('folder.deleteEmpty'))
  return parts.join(' ')
}

// Only the folder's owner and admins can delete it, so only they see the button
const canDelete = computed(
  () =>
    !!currentUser.user &&
    (currentUser.user.type === 'ADMIN' || folder.value?.user_id === currentUser.user.id),
)

const deleteFolder = async () => {
  let summary: DeleteSummary | undefined
  try {
    summary = (await client.get(`/api/v2/folder/${folder.value?.id}/delete-summary`)).data
  } catch {
    summary = undefined
  }
  confirm.require({
    message: deleteMessage(summary),
    header: t('folder.deleteTitle'),
    acceptLabel: t('common.delete'),
    acceptProps: { severity: 'danger' },
    rejectLabel: t('common.cancel'),
    rejectProps: { severity: 'contrast', text: true },
    accept: async () => {
      try {
        const result = (await client.delete(`/api/v2/folder/${folder.value?.id}`)).data
        if (!result?.success) throw new Error()
        router.push({ name: 'home-page' })
      } catch {
        toast.add({ severity: 'error', summary: t('folder.deleteFailed'), life: 5000 })
      }
    },
  })
}
</script>

<template>
  <main class="mx-auto w-full max-w-[1200px]">
    <ErrorContainer v-if="error" :error="error as any" />
    <LoadingContainer v-else-if="isLoading" class="flex items-center justify-center p-3" />
    <div v-else-if="folder">
      <div class="mb-6 flex items-center justify-between">
        <h1 class="text-2xl font-bold" v-view-transition-name="`folder-${folder.id}-title`">
          {{ folder.name }}
        </h1>

        <Button
          v-if="canDelete"
          icon="ti ti-trash text-lg"
          text
          severity="contrast"
          :aria-label="$t('common.delete')"
          @click="deleteFolder"
        />
      </div>
      <div class="mb-14">
        <h2 class="mb-4 text-xl font-bold">{{ $t('paste.folders') }}</h2>

        <FolderList :folders="folder.children" :parent="folder.id" />
      </div>

      <div>
        <h2 class="mb-4 text-xl font-bold">{{ $t('paste.pastes') }}</h2>

        <PasteList :pastes="folder.pastes" />
      </div>
    </div>
  </main>
</template>
