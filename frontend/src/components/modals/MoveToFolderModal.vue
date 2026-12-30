<script setup lang="ts">
// Admin only: file any paste (text or file upload) in any user's folder, or take it out of its folder.
// The paste keeps its owner; only where it's filed changes.
import Dialog from 'primevue/dialog'
import Button from 'primevue/button'
import Select from 'primevue/select'
import { useTranslation } from 'i18next-vue'
import { ref, watch } from 'vue'
import { useDebounceFn } from '@vueuse/core'
import { useToast } from 'primevue/usetoast'
import { client } from '@/main.ts'
import type { Paste } from '@/types/paste.ts'
import type { Folder } from '@/types/folder.ts'

const props = defineProps<{ paste?: Paste }>()
const visible = defineModel<boolean>('visible', { default: false })
const emit = defineEmits<{ moved: [folderId: string] }>()

const { t } = useTranslation()
const toast = useToast()

type Option = { label: string; owner?: string; value: string }

const NO_FOLDER = ''
const options = ref<Option[]>([])
const selected = ref<string>(NO_FOLDER)
const loading = ref(false)
const saving = ref(false)
const ownerNames = new Map<string, string>()

const ownerName = async (userId?: string) => {
  if (!userId) return undefined
  if (!ownerNames.has(userId)) {
    try {
      const user = (await client.get(`/api/v2/admin/users/${userId}`)).data
      ownerNames.set(userId, user.display_name || user.name || userId)
    } catch {
      ownerNames.set(userId, userId)
    }
  }
  return ownerNames.get(userId)
}

const toOptions = async (folders: Folder[]) =>
  Promise.all(
    folders.map(async (folder) => ({
      label: folder.name,
      owner: await ownerName(folder.user_id),
      value: folder.id,
    })),
  )

const loadFolders = async (search?: string) => {
  loading.value = true
  try {
    // Admins get every user's folders from this list
    const folders = (
      await client.get('/api/v2/folder', {
        params: { page_limit: 50, search: search || undefined },
      })
    ).data as Folder[]
    const list = await toOptions(folders)
    // Keep the paste's current folder in the list even when the search doesn't match it
    const current = props.paste?.folder
    if (current && !list.some((option) => option.value === current)) {
      try {
        const folder = (
          await client.get(`/api/v2/folder/${current}`, { params: { hide_children: 'true' } })
        ).data as Folder
        list.unshift(...(await toOptions([folder])))
      } catch {
        // The folder is gone; the paste can still be moved
      }
    }
    options.value = [{ label: t('folder.moveNoFolder'), value: NO_FOLDER }, ...list]
  } finally {
    loading.value = false
  }
}

const onFilter = useDebounceFn((event: { value: string }) => loadFolders(event.value), 300)

watch(visible, (open) => {
  if (!open) return
  selected.value = props.paste?.folder || NO_FOLDER
  loadFolders()
})

const move = async () => {
  if (!props.paste?.id) return
  saving.value = true
  try {
    await client.put(`/api/v2/paste/${props.paste.id}`, { folder: selected.value })
    const option = options.value.find((o) => o.value === selected.value)
    toast.add({
      severity: 'success',
      summary: selected.value
        ? t('folder.movedTo', { folder: option?.label || selected.value })
        : t('folder.movedOut'),
      life: 3000,
    })
    emit('moved', selected.value)
    visible.value = false
  } catch (e) {
    const message = (e as { response?: { data?: { message?: string } } })?.response?.data?.message
    toast.add({ severity: 'error', summary: t('folder.moveFailed'), detail: message, life: 5000 })
  }
  saving.value = false
}
</script>
<template>
  <Dialog
    v-model:visible="visible"
    modal
    :header="$t('folder.moveTitle')"
    class="w-[32rem] max-w-full"
  >
    <div class="flex flex-col gap-3">
      <p class="text-sm text-neutral-600 dark:text-neutral-300">
        {{ $t('folder.moveHint', { title: paste?.title || paste?.id }) }}
      </p>
      <label for="move-folder" class="text-sm font-medium">{{ $t('folder.moveLabel') }}</label>
      <Select
        v-model="selected"
        input-id="move-folder"
        :options="options"
        option-label="label"
        option-value="value"
        filter
        :filter-placeholder="$t('folder.moveSearch')"
        :loading="loading"
        fluid
        @filter="onFilter"
      >
        <template #option="{ option }">
          <div class="flex w-full items-center justify-between gap-3">
            <span class="flex items-center gap-2">
              <i :class="option.value ? 'ti ti-folder' : 'ti ti-folder-off'" />
              {{ option.label }}
            </span>
            <span v-if="option.owner" class="text-xs text-neutral-500 dark:text-neutral-400">
              @{{ option.owner }}
            </span>
          </div>
        </template>
      </Select>
      <div class="flex justify-end gap-2">
        <Button text severity="contrast" :label="$t('common.cancel')" @click="visible = false" />
        <Button
          :label="$t('folder.moveConfirm')"
          icon="ti ti-folder-share"
          :loading="saving"
          :disabled="selected === (paste?.folder || NO_FOLDER)"
          @click="move"
        />
      </div>
    </div>
  </Dialog>
</template>
