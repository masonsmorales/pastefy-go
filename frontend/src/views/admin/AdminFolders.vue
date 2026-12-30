<script setup lang="ts">
import { formatDateTime } from '@/utils/time.ts'
import { computed, ref, watch } from 'vue'
import { useAsyncState, useDebounceFn, useTitle } from '@vueuse/core'
import { useRouteQuery } from '@vueuse/router'
import Button from 'primevue/button'
import InputText from 'primevue/inputtext'
import Select from 'primevue/select'
import { client } from '@/main.ts'
import type { Folder } from '@/types/folder.ts'
import LoadingContainer from '@/components/LoadingContainer.vue'
import ErrorContainer from '@/components/ErrorContainer.vue'
import Pagination from '@/components/Pagination.vue'

useTitle('Folders - Admin | pastefy')

// Every user's folders (the folder list returns all folders to admins)
const page = useRouteQuery('page', 1, { transform: Number })
const pageLimit = useRouteQuery('pageLimit', 20, { transform: Number })
const search = useRouteQuery('search', '')

const pageSizeOptions = [10, 20, 50].map((value) => ({ label: `${value} / page`, value }))

const ownerNames = ref<Record<string, string>>({})

const {
  isLoading,
  state: folders,
  error,
  execute: load,
} = useAsyncState(async () => {
  const list = (
    await client.get('/api/v2/folder', {
      params: {
        page: page.value,
        page_limit: pageLimit.value,
        search: search.value || undefined,
      },
    })
  ).data as Folder[]
  // Show owners by name; look up only the ones not seen yet
  const missing = [
    ...new Set(list.map((f) => f.user_id).filter((id): id is string => !!id)),
  ].filter((id) => !(id in ownerNames.value))
  await Promise.all(
    missing.map(async (id) => {
      try {
        const user = (await client.get(`/api/v2/admin/users/${id}`)).data
        ownerNames.value[id] = user.display_name || user.name || id
      } catch {
        ownerNames.value[id] = id
      }
    }),
  )
  return list
}, undefined)

const hasNext = computed(() => (folders.value?.length || 0) >= pageLimit.value)

const reloadFirstPage = () => {
  if (page.value !== 1) {
    page.value = 1
    return
  }
  load()
}

watch(page, () => load())
watch(pageLimit, () => reloadFirstPage())
watch(search, useDebounceFn(reloadFirstPage, 250))
</script>
<template>
  <div class="flex flex-col gap-5">
    <section
      class="grid gap-3 rounded-2xl border border-neutral-200 bg-white/80 p-4 xl:grid-cols-[minmax(0,1fr)_180px] dark:border-neutral-800 dark:bg-neutral-900/70"
    >
      <InputText v-model="search" fluid :placeholder="$t('views.adminFolders.searchByName')" />
      <Select
        v-model="pageLimit"
        :options="pageSizeOptions"
        option-label="label"
        option-value="value"
        fluid
      />
    </section>

    <ErrorContainer v-if="error" :error="error as any" />
    <LoadingContainer v-else-if="isLoading" class="flex items-center justify-center p-3" />
    <div v-else-if="folders" class="flex flex-col gap-3">
      <div
        v-if="folders.length === 0"
        class="rounded-2xl border border-dashed border-neutral-300 bg-white/80 p-8 text-center text-sm text-neutral-500 dark:border-neutral-700 dark:bg-neutral-900/60 dark:text-neutral-400"
      >
        {{ $t('views.adminFolders.noFolders') }}
      </div>

      <div
        v-for="folder in folders"
        :key="folder.id"
        class="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-neutral-200 bg-neutral-100 p-3 dark:border-neutral-700 dark:bg-neutral-800"
      >
        <div class="min-w-0">
          <router-link
            :to="{ name: 'folder', params: { folder: folder.id } }"
            class="flex items-center gap-2 font-semibold hover:underline"
          >
            <i class="ti ti-folder" />
            <span class="truncate">{{ folder.name }}</span>
          </router-link>
          <div class="mt-1 flex flex-wrap gap-3 text-sm text-neutral-500 dark:text-neutral-400">
            <span v-if="folder.created">{{ formatDateTime(folder.created) }}</span>
            <span v-if="folder.user_id">
              {{ $t('views.adminPastes.by') }}
              {{ ownerNames[folder.user_id] || folder.user_id }}
            </span>
          </div>
        </div>
        <div class="flex flex-wrap gap-2">
          <Button
            as="router-link"
            :to="{ name: 'folder', params: { folder: folder.id } }"
            size="small"
            outlined
            severity="contrast"
            :label="$t('common.open')"
            icon="ti ti-external-link"
          />
          <Button
            v-if="folder.user_id"
            as="router-link"
            :to="{
              name: 'admin-pastes',
              query: {
                userId: folder.user_id,
                userName: ownerNames[folder.user_id] || folder.user_id,
                page: '1',
              },
            }"
            size="small"
            text
            severity="contrast"
            :label="$t('views.adminPastes.moreFromUser')"
            icon="ti ti-filter"
          />
        </div>
      </div>

      <Pagination
        v-model:page="page"
        :has-next="hasNext"
        :loading="isLoading"
        @update:page="load"
      />
    </div>
  </div>
</template>
