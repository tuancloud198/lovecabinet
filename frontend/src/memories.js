// Memories are loaded by each screen for what it shows (backend memories/ filters, compact shape: no comments,
// lighter photos), not all at once when the app opens. Screens refresh after every load() (state.version
// changes) and re-check every few seconds while a new photo is still processing.
import { ref, watch, onBeforeUnmount, getCurrentInstance } from 'vue'
import { api } from '@/api.js'
import { state } from '@/store.js'

/** The compact list for some filters: jar, from, to, dates, ids, located, recent, limit (backend filter_memories). */
export function fetchMemories(filters) {
  const query = new URLSearchParams({ compact: '1' })
  for (const [key, value] of Object.entries(filters)) if (value !== undefined && value !== null && value !== '') query.set(key, value)
  return api(`memories/?${query}`)
}

const pending = photos => (photos || []).some(p => p.status === 'processing' || p.status === 'uploading')
const POLL_MS = 3000
const POLL_MAX = 20 // about a minute

// Shared by useMemories/useMemory: fetch now, again after every load(), and while photos are processing.
function useLoader(key, fetcher, hasPending, onData) {
  const loaded = ref(false)
  let timer = null
  let checks = 0
  let seq = 0
  async function refresh() {
    clearTimeout(timer)
    const mine = ++seq
    let data
    try {
      data = await fetcher()
    } catch {
      return // keep what's shown; the next load() tries again
    }
    if (mine !== seq) return // a newer request (other filters) already answered
    onData(data)
    loaded.value = true
    if (data && hasPending(data) && checks++ < POLL_MAX) timer = setTimeout(refresh, POLL_MS)
    else checks = 0
  }
  watch([key, () => state.version], refresh, { immediate: true })
  if (getCurrentInstance()) onBeforeUnmount(() => { clearTimeout(timer); seq++ })
  return { loaded, refresh }
}

/**
 * A screen's memories. filters(): an object of filters, or null for none (nothing to load yet).
 * Returns { memories (ref, newest date first), loaded, refresh }.
 */
export function useMemories(filters) {
  const memories = ref([])
  const { loaded, refresh } = useLoader(
    () => JSON.stringify(filters()),
    () => (filters() ? fetchMemories(filters()) : Promise.resolve([])),
    list => list.some(m => pending(m.photos)),
    list => { memories.value = list },
  )
  return { memories, loaded, refresh }
}

/** One memory with everything (comments, full photos): GET memories/<id>/. id(): the memory's id. */
export function useMemory(id) {
  const memory = ref(null)
  watch(id, () => { memory.value = null }, { flush: 'sync' }) // don't show the previous memory meanwhile
  const { loaded, refresh } = useLoader(
    () => id(),
    () => api(`memories/${id()}/`),
    m => pending(m.photos),
    m => { memory.value = m },
  )
  return { memory, loaded, refresh }
}
