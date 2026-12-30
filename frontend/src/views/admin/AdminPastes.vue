<script setup lang="ts">
import { formatDateTime } from '@/utils/time.ts'
import { useTranslation } from 'i18next-vue'
import { computed, ref, watch } from 'vue'
import { useAsyncState, useDebounceFn, useTitle } from '@vueuse/core'
import { useRouteQuery } from '@vueuse/router'
import Button from 'primevue/button'
import InputText from 'primevue/inputtext'
import Select from 'primevue/select'
import Tag from 'primevue/tag'
import { useConfirm } from 'primevue/useconfirm'
import { useToast } from 'primevue/usetoast'
import { client } from '@/main.ts'
import type { Paste, PasteVisibility } from '@/types/paste.ts'
import LoadingContainer from '@/components/LoadingContainer.vue'
import ErrorContainer from '@/components/ErrorContainer.vue'
import Pagination from '@/components/Pagination.vue'
import PasteCard from '@/components/lists/PasteCard.vue'
import MoveToFolderModal from '@/components/modals/MoveToFolderModal.vue'

useTitle('Pastes - Admin | pastefy')

const { t } = useTranslation()
const page = useRouteQuery('page', 1, { transform: Number })
const pageLimit = useRouteQuery('pageLimit', 10, { transform: Number })
const search = useRouteQuery('search', '')
const visibility = useRouteQuery<PasteVisibility | ''>('visibility', '')
const sort = useRouteQuery('sort', 'createdAt')
const userId = useRouteQuery('userId', '')
const userName = useRouteQuery('userName', '')
// 'users' lists only pastes made by signed-in users (the admin home's "Logged in Pastes" count)
const owner = useRouteQuery<'users' | ''>('owner', '')
// 's3' lists only pastes stored in MinIO/S3 (the admin home's "S3 Pastes" count)
const storage = useRouteQuery<'s3' | ''>('storage', '')

const visibilityOptions: Array<{ label: string; value: PasteVisibility | '' }> = [
  {
    get label() {
      return t('views.adminPastes.options.allVisibilities')
    },
    value: '',
  },
  {
    get label() {
      return t('views.adminPastes.options.public')
    },
    value: 'PUBLIC',
  },
  {
    get label() {
      return t('views.adminPastes.options.unlisted')
    },
    value: 'UNLISTED',
  },
  {
    get label() {
      return t('views.adminPastes.options.private')
    },
    value: 'PRIVATE',
  },
]

const sortOptions = [
  {
    get label() {
      return t('views.adminPastes.options.newestFirst')
    },
    value: 'createdAt',
  },
  {
    get label() {
      return t('views.adminPastes.options.oldestFirst')
    },
    value: '+createdAt',
  },
]

const pageSizeOptions = [10, 20, 50].map((value) => ({
  label: `${value} / page`,
  value,
}))

const listFilters = () => {
  const conditions: Record<string, unknown>[] = []
  if (visibility.value) conditions.push({ visibility: visibility.value })
  if (userId.value) conditions.push({ userId: userId.value })
  else if (owner.value === 'users') conditions.push({ userId: { $notNull: true } })
  if (storage.value === 's3') conditions.push({ storageType: 'S3' })
  if (!conditions.length) return {}
  return { filters: JSON.stringify({ $and: conditions }) }
}

const {
  isLoading,
  state: pastes,
  error,
  execute: load,
} = useAsyncState(async () => {
  return (
    await client.get('/api/v2/paste', {
      params: {
        page: page.value,
        page_limit: pageLimit.value,
        search: search.value || undefined,
        sort: sort.value || undefined,
        shorten_content: 'true',
        ...listFilters(),
      },
    })
  ).data as Paste[]
}, undefined)

const hasNext = computed(() => (pastes.value?.length || 0) >= pageLimit.value)
const confirm = useConfirm()

const reloadFirstPage = () => {
  if (page.value !== 1) {
    page.value = 1
    return
  }
  load()
}

const debouncedReloadFirstPage = useDebounceFn(reloadFirstPage, 250)

watch(page, () => load())
watch([pageLimit, visibility, sort, userId, owner, storage], () => reloadFirstPage())
watch(search, () => debouncedReloadFirstPage())

const clearUserFilter = () => {
  userId.value = ''
  userName.value = ''
}

const clearOwnerFilter = () => {
  owner.value = ''
}

const clearStorageFilter = () => {
  storage.value = ''
}

const deletePaste = async (id?: string) => {
  if (!id) return

  confirm.require({
    message: t('paste.deleteConfirm'),
    header: t('paste.deleteTitle'),
    acceptLabel: t('common.delete'),
    acceptProps: { severity: 'danger' },
    accept: async () => {
      await client.delete(`/api/v2/paste/${id}`)
      load()
    },
  })
}

// Admins can change any paste's visibility from this list
const toast = useToast()
const savingVisibilityFor = ref<string>()

const visibilityChoices = (paste: Paste) =>
  visibilityOptions
    .filter((option) => option.value)
    .map((option) => ({
      label: option.label,
      value: option.value,
      // Only the owner can open a private paste, so a paste with no owner can't be private
      disabled: option.value === 'PRIVATE' && !paste.user_id,
    }))

const changeVisibility = async (paste: Paste, value: PasteVisibility) => {
  if (!paste.id || !value || value === paste.visibility) return
  const previous = paste.visibility
  const label = visibilityOptions.find((option) => option.value === value)?.label || value
  savingVisibilityFor.value = paste.id
  paste.visibility = value
  try {
    await client.put(`/api/v2/paste/${paste.id}`, { visibility: value })
    toast.add({
      severity: 'success',
      summary: t('views.adminPastes.visibilityChanged', { visibility: label }),
      life: 3000,
    })
    // The row no longer matches a visibility filter, so refresh the list
    if (visibility.value && visibility.value !== value) load()
  } catch (e) {
    paste.visibility = previous
    const message = (e as { response?: { data?: { message?: string } } })?.response?.data?.message
    toast.add({
      severity: 'error',
      summary: t('views.adminPastes.visibilityChangeFailed'),
      detail: message,
      life: 5000,
    })
  }
  savingVisibilityFor.value = undefined
}

// Admins can file any paste in any user's folder; the row shows the folder it's in
const folderNames = ref<Record<string, string>>({})
const loadFolderNames = async (list?: Paste[]) => {
  const ids = [...new Set((list || []).map((p) => p.folder).filter((id): id is string => !!id))]
  await Promise.all(
    ids
      .filter((id) => !(id in folderNames.value))
      .map(async (id) => {
        try {
          const folder = (
            await client.get(`/api/v2/folder/${id}`, { params: { hide_children: 'true' } })
          ).data
          folderNames.value[id] = folder.name
        } catch {
          folderNames.value[id] = id
        }
      }),
  )
}
watch(pastes, (list) => loadFolderNames(list))

const moveTarget = ref<Paste>()
const moveVisible = ref(false)
const openMove = (paste: Paste) => {
  moveTarget.value = paste
  moveVisible.value = true
}
// Reload so the row shows its new folder
const onMoved = () => load()

const formatDate = (value?: string) => {
  if (!value) return t('common.unknownDate')
  return formatDateTime(value)
}
</script>
<template>
  <div class="flex flex-col gap-5">
    <section
      class="grid gap-3 rounded-2xl border border-neutral-200 bg-white/80 p-4 xl:grid-cols-[minmax(0,1fr)_220px_220px_180px] dark:border-neutral-800 dark:bg-neutral-900/70"
    >
      <InputText
        v-model="search"
        fluid
        :placeholder="$t('views.adminPastes.searchByTitleContentOrCreator')"
      />
      <Select
        v-model="visibility"
        :options="visibilityOptions"
        option-label="label"
        option-value="value"
        fluid
      />
      <Select
        v-model="sort"
        :options="sortOptions"
        option-label="label"
        option-value="value"
        fluid
      />
      <Select
        v-model="pageLimit"
        :options="pageSizeOptions"
        option-label="label"
        option-value="value"
        fluid
      />
    </section>

    <div class="flex flex-wrap items-center gap-2 text-sm text-neutral-500 dark:text-neutral-400">
      <span>{{ $t('common.filters') }}</span>
      <Tag :value="search ? `Search: ${search}` : 'No search'" severity="contrast" />
      <Tag
        :value="visibility ? `Visibility: ${visibility}` : 'All visibilities'"
        :severity="visibility ? 'info' : 'contrast'"
      />
      <Tag v-if="userId" :value="`User: ${userName || userId}`" severity="warn" />
      <template v-else-if="owner === 'users'">
        <Tag :value="$t('views.adminPastes.signedInUsersOnly')" severity="warn" />
        <Button
          size="small"
          text
          severity="contrast"
          icon="ti ti-x"
          :label="$t('views.adminPastes.clearOwnerFilter')"
          @click="clearOwnerFilter"
        />
      </template>
      <Button
        v-if="userId"
        size="small"
        text
        severity="contrast"
        icon="ti ti-x"
        :label="$t('views.adminPastes.clearUserFilter')"
        @click="clearUserFilter"
      />
      <template v-if="storage === 's3'">
        <Tag :value="$t('views.adminPastes.storedInS3')" severity="warn" />
        <Button
          size="small"
          text
          severity="contrast"
          icon="ti ti-x"
          :label="$t('views.adminPastes.clearStorageFilter')"
          @click="clearStorageFilter"
        />
      </template>
    </div>

    <ErrorContainer v-if="error" :error="error as any" />
    <LoadingContainer v-else-if="isLoading" class="flex items-center justify-center p-3" />
    <div v-else-if="pastes" class="flex flex-col gap-5">
      <div
        v-if="pastes.length === 0"
        class="rounded-2xl border border-dashed border-neutral-300 bg-white/80 p-8 text-center text-sm text-neutral-500 dark:border-neutral-700 dark:bg-neutral-900/60 dark:text-neutral-400"
      >
        {{ $t('views.adminPastes.noPastesMatchTheCurrentFilters') }}
      </div>

      <div v-for="paste in pastes" :key="paste.id">
        <PasteCard :paste link-class="rounded-b-none" @deleted="load()" />
        <div
          class="flex items-center justify-between rounded-xl rounded-t-none border border-t-0 border-neutral-200 bg-neutral-100 p-3 dark:border-neutral-700 dark:bg-neutral-800"
        >
          <div class="min-w-0 space-y-3">
            <div
              class="flex flex-wrap items-center gap-3 text-sm text-neutral-500 dark:text-neutral-400"
            >
              <span>{{ formatDate(paste.created_at) }}</span>
              <span v-if="paste.user?.name">
                {{ $t('views.adminPastes.by') }}
                <router-link
                  :to="{ name: 'user', params: { user: paste.user.name } }"
                  class="font-medium text-neutral-700 hover:underline dark:text-neutral-200"
                >
                  @{{ paste.user.name }}
                </router-link>
              </span>
              <span v-else-if="paste.user_id">User ID: {{ paste.user_id }}</span>
              <span v-if="paste.tags?.length">#{{ paste.tags.join(' #') }}</span>
              <router-link
                v-if="paste.folder"
                :to="{ name: 'folder', params: { folder: paste.folder } }"
                class="inline-flex items-center gap-1 hover:underline"
              >
                <i class="ti ti-folder" />
                {{ $t('views.adminPastes.inFolder', { folder: folderNames[paste.folder] || '…' }) }}
              </router-link>
            </div>
          </div>

          <div class="flex flex-wrap gap-2 xl:max-w-[28rem] xl:justify-end">
            <Select
              :model-value="paste.visibility"
              :options="visibilityChoices(paste)"
              option-label="label"
              option-value="value"
              option-disabled="disabled"
              size="small"
              :loading="savingVisibilityFor === paste.id"
              :disabled="savingVisibilityFor === paste.id"
              :aria-label="$t('views.adminPastes.changeVisibility')"
              v-tooltip.top="{ value: $t('views.adminPastes.changeVisibility'), showDelay: 500 }"
              @update:model-value="(value) => changeVisibility(paste, value)"
            />
            <Button
              size="small"
              outlined
              severity="contrast"
              :label="$t('views.adminPastes.moveToFolder')"
              icon="ti ti-folder-share"
              @click="openMove(paste)"
            />
            <Button
              as="router-link"
              :to="{ name: 'paste', params: { paste: paste.id } }"
              size="small"
              outlined
              severity="contrast"
              :label="$t('common.open')"
              icon="ti ti-external-link"
            />
            <Button
              v-if="paste.user_id"
              as="router-link"
              :to="{
                name: 'admin-pastes',
                query: {
                  userId: paste.user_id,
                  userName: paste.user?.display_name || paste.user?.name || paste.user_id,
                  page: '1',
                },
              }"
              size="small"
              text
              severity="contrast"
              :label="$t('views.adminPastes.moreFromUser')"
              icon="ti ti-filter"
            />
            <Button
              v-if="paste.user?.name"
              as="router-link"
              :to="{ name: 'user', params: { user: paste.user.name } }"
              size="small"
              text
              severity="contrast"
              :label="$t('common.profile')"
              icon="ti ti-user"
            />
            <Button
              severity="danger"
              size="small"
              text
              :label="$t('common.delete')"
              icon="ti ti-trash"
              @click="deletePaste(paste.id)"
            />
          </div>
        </div>
      </div>

      <Pagination
        v-model:page="page"
        :has-next="hasNext"
        :loading="isLoading"
        @update:page="load"
      />
    </div>
    <MoveToFolderModal v-model:visible="moveVisible" :paste="moveTarget" @moved="onMoved" />
  </div>
</template>
