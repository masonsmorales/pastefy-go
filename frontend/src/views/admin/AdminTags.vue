<script setup lang="ts">
import { computed, watch } from 'vue'
import { useAsyncState, useDebounceFn, useTitle } from '@vueuse/core'
import { useRouteQuery } from '@vueuse/router'
import InputText from 'primevue/inputtext'
import Select from 'primevue/select'
import { client } from '@/main.ts'
import type { Tag } from '@/types/tags.ts'
import LoadingContainer from '@/components/LoadingContainer.vue'
import ErrorContainer from '@/components/ErrorContainer.vue'
import Pagination from '@/components/Pagination.vue'

useTitle('Tags - Admin | pastefy')

// Every tag, most used first
const page = useRouteQuery('page', 1, { transform: Number })
const pageLimit = useRouteQuery('pageLimit', 50, { transform: Number })
const search = useRouteQuery('search', '')

const pageSizeOptions = [20, 50, 100].map((value) => ({ label: `${value} / page`, value }))

const {
  isLoading,
  state: tags,
  error,
  execute: load,
} = useAsyncState(async () => {
  return (
    await client.get('/api/v2/public/tags', {
      params: {
        page: page.value,
        page_limit: pageLimit.value,
        search: search.value || undefined,
      },
    })
  ).data as Tag[]
}, undefined)

const hasNext = computed(() => (tags.value?.length || 0) >= pageLimit.value)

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
      <InputText v-model="search" fluid :placeholder="$t('views.adminTags.searchByName')" />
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
    <div v-else-if="tags" class="flex flex-col gap-3">
      <div
        v-if="tags.length === 0"
        class="rounded-2xl border border-dashed border-neutral-300 bg-white/80 p-8 text-center text-sm text-neutral-500 dark:border-neutral-700 dark:bg-neutral-900/60 dark:text-neutral-400"
      >
        {{ $t('views.adminTags.noTags') }}
      </div>

      <div class="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
        <router-link
          v-for="tag in tags"
          :key="tag.tag"
          :to="{ name: 'tag', params: { tag: tag.tag } }"
          class="flex items-center justify-between gap-3 rounded-xl border border-neutral-200 bg-neutral-100 p-3 transition-all hover:-translate-y-0.5 hover:bg-white dark:border-neutral-700 dark:bg-neutral-800 dark:hover:bg-neutral-900"
        >
          <span class="flex min-w-0 items-center gap-2 font-semibold">
            <i :class="`ti ti-${tag.icon || 'hash'}`" />
            <span class="truncate">{{ tag.display_name || tag.tag }}</span>
          </span>
          <span class="shrink-0 text-sm text-neutral-500 dark:text-neutral-400">
            {{ $t('views.adminTags.pasteCount', { count: tag.paste_count }) }}
          </span>
        </router-link>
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
