import { ref, watch } from 'vue'
import { defineStore } from 'pinia'
import type {
  MultiPastePart,
  Paste,
  PasteFileInfo,
  PasteType,
  PasteVisibility,
} from '@/types/paste.ts'
import CryptoJS from 'crypto-js'
import { useAppInfoStore } from '@/stores/app-info.ts'
import { useConfig } from '@/composables/config.ts'
import router from '@/router'
import { client } from '@/main.ts'

export const useCurrentPasteStore = defineStore('current-paste', () => {
  const config = useConfig()
  const title = ref('')
  const contents = ref('')
  const visibility = ref<PasteVisibility>(config.value.defaultVisibility || 'PUBLIC')

  const currentId = ref<string | undefined>(undefined)
  const expiresAt = ref<string | undefined>(undefined)
  const expiresAtEnabled = ref(false)
  const type = ref<PasteType>('PASTE')
  const multiPastes = ref<MultiPastePart[]>([])
  const currentMultiPasteIndex = ref<undefined | number>(undefined)
  const encrypted = ref(false)
  const password = ref('')
  const tags = ref<string[]>([])
  const forkedFrom = ref<string | undefined>(undefined)
  const folder = ref<string | undefined>(undefined)
  const ai = ref<boolean>(true)
  // File uploads: the chosen file, or the file of a FILE paste being edited (which can't be replaced)
  const file = ref<File | undefined>(undefined)
  const existingFile = ref<PasteFileInfo | undefined>(undefined)

  const appInfo = useAppInfoStore()

  function setMode(mode: 'text' | 'file') {
    if (mode === 'file') {
      type.value = 'FILE'
      multiPastes.value = []
      currentMultiPasteIndex.value = undefined
      encrypted.value = false
      password.value = ''
    } else {
      type.value = 'PASTE'
      file.value = undefined
    }
  }

  function chooseFile(chosen: File | undefined) {
    if (!chosen) return
    setMode('file')
    const previousName = file.value?.name
    file.value = chosen
    // Use the file name as the title unless the title was typed by hand
    if (!title.value || title.value === previousName) title.value = chosen.name
  }

  function removeFile() {
    if (title.value === file.value?.name) title.value = ''
    file.value = undefined
  }

  /** Uploads the chosen file with the current title, visibility, tags, folder and expiry. */
  async function uploadFile(onProgress?: (fraction: number) => void): Promise<Paste> {
    const form = new FormData()
    form.append('file', file.value!)
    if (title.value) form.append('title', title.value)
    form.append('visibility', visibility.value)
    const cleanTags = (tags.value || []).map((t) => t.trim()).filter(Boolean)
    if (cleanTags.length) form.append('tags', cleanTags.join(','))
    if (folder.value) form.append('folder', folder.value)
    if (expiresAtEnabled.value && expiresAt.value) form.append('expire_at', expiresAt.value)
    const res = await client.post('/api/v2/paste/file', form, {
      onUploadProgress: (e) => {
        if (e.total) onProgress?.(e.loaded / e.total)
      },
    })
    return res.data.paste as Paste
  }

  function forkFrom(paste: Paste) {
    title.value = paste.title
    contents.value = paste.content
    forkedFrom.value = paste.id

    if (paste.type === 'MULTI_PASTE') {
      multiPastes.value = JSON.parse(paste.content)
      type.value = 'MULTI_PASTE'
      selectMultiPart(0)
    }

    if (window.innerWidth < 768) {
      router.push({ name: 'home' })
    } else {
      config.value.sideBarShown = true
    }
  }

  function editFrom(paste: Paste, pw?: string) {
    if (paste.type === 'FILE') {
      clear()
      type.value = 'FILE'
      title.value = paste.title
      existingFile.value = paste.file
      if (window.innerWidth < 768) router.push({ name: 'home' })
      else config.value.sideBarShown = true
    } else {
      forkFrom(paste)
    }
    forkedFrom.value = undefined
    password.value = pw || ''

    folder.value = paste.folder
    encrypted.value = paste.encrypted
    visibility.value = paste.visibility
    currentId.value = paste.id
    tags.value = paste.tags || []
    expiresAt.value = paste.expire_at
    if (expiresAt.value) expiresAtEnabled.value = true
  }

  function addMultiPart() {
    const i =
      multiPastes.value.push({
        name: '',
        contents: '',
      }) - 1
    if (i === 0) {
      multiPastes.value[0].name = title.value
      multiPastes.value[0].contents = contents.value
      title.value = ''
    }
    selectMultiPart(i)
    type.value = 'MULTI_PASTE'
  }

  function selectMultiPart(index: number) {
    currentMultiPasteIndex.value = index
    const part = multiPastes.value[index]
    if (part) contents.value = part.contents
  }

  function removeMultiPart(index: number) {
    if (multiPastes.value.length === 1) {
      type.value = 'PASTE'
      currentMultiPasteIndex.value = undefined
      contents.value = multiPastes.value[0].contents
      title.value = multiPastes.value[0].name
    }
    multiPastes.value.splice(index, 1)
    selectMultiPart(0)
  }

  function getCurrentMultiPart() {
    return multiPastes.value[currentMultiPasteIndex.value!]
  }

  // When editing, an empty value tells the server to remove the folder or expiry; leaving it out keeps the old one
  function editedFolder() {
    return folder.value || (currentId.value ? '' : undefined)
  }
  function editedExpiry() {
    return (expiresAtEnabled.value && expiresAt.value) || (currentId.value ? '' : undefined)
  }

  function toPaste(): Paste {
    if (type.value === 'FILE') {
      // Editing a file paste: only its details change, never the file
      return {
        title: title.value,
        visibility: visibility.value,
        tags: tags.value,
        folder: editedFolder(),
        expire_at: editedExpiry(),
      } as Paste
    }
    const paste: Paste = {
      content: contents.value,
      title: title.value,
      encrypted: encrypted.value,
      visibility: visibility.value,
      type: type.value,
      tags: tags.value,
      forked_from: forkedFrom.value,
      folder: editedFolder(),
      expire_at: editedExpiry(),
      ai: ai.value,
    }

    if (type.value === 'MULTI_PASTE') {
      paste.content = JSON.stringify(multiPastes.value)
    }

    if (password.value) paste.encrypted = true

    if (!password.value && paste.encrypted) {
      password.value =
        Math.random().toString(36).substring(3) + Math.random().toString(36).substring(3)
    }

    if (paste.encrypted) {
      paste.title = CryptoJS.AES.encrypt(paste.title, password.value).toString()
      paste.content = CryptoJS.AES.encrypt(paste.content, password.value).toString()
    }

    return paste
  }

  // Expiry is sent as an ISO-8601 time in UTC, for example 2026-12-30T02:00:00.000Z
  function defaultExpiry() {
    return new Date(Date.now() + 24 * 60 * 60 * 1000).toISOString()
  }

  // When "Expires" is turned on and no date is set yet, prefill 24 hours from now.
  watch(expiresAtEnabled, (enabled) => {
    if (enabled && !expiresAt.value) expiresAt.value = defaultExpiry()
  })

  // Encrypted pastes can't be public (the UI hides that option), so fall back to unlisted.
  watch([encrypted, password, visibility], () => {
    if ((encrypted.value || password.value) && visibility.value === 'PUBLIC') {
      visibility.value = 'UNLISTED'
    }
  })

  watch(contents, (newContents) => {
    if (currentMultiPasteIndex.value !== undefined) {
      multiPastes.value[currentMultiPasteIndex.value].contents = newContents
    }
  })

  function clear() {
    title.value = ''
    contents.value = ''
    multiPastes.value = []
    currentMultiPasteIndex.value = undefined
    encrypted.value = appInfo.appInfo?.encryption_is_default || false
    password.value = ''
    visibility.value = config.value.defaultVisibility || 'PUBLIC'
    currentId.value = undefined
    tags.value = []
    forkedFrom.value = undefined
    folder.value = undefined
    expiresAt.value = expiresAtEnabled.value ? defaultExpiry() : undefined
    type.value = 'PASTE'
    file.value = undefined
    existingFile.value = undefined
  }

  return {
    title,
    contents,
    forkFrom,
    multiPastes,
    currentMultiPasteIndex,
    addMultiPart,
    selectMultiPart,
    type,
    removeMultiPart,
    getCurrentMultiPart,
    toPaste,
    clear,
    encrypted,
    password,
    visibility,
    editFrom,
    currentId,
    folder,
    forkedFrom,
    expiresAt,
    expiresAtEnabled,
    tags,
    ai,
    file,
    existingFile,
    setMode,
    chooseFile,
    removeFile,
    uploadFile,
  }
})
