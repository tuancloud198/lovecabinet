import { reactive, computed } from 'vue'
import { api, getToken, setToken, TOKEN_KEY } from '@/api.js'
import { clearPhotos, mediaAccess } from '@/photos.js'

const emptyInvites = () => ({ received: [], sent: [] })

export const state = reactive({
  token: getToken(),
  me: null,
  couple: null,
  cabinets: [],
  jars: [],
  recentMemories: [], // the latest memories added (bootstrap): notifications; screens load their own (memories.js)
  recentComments: [], // the couple's latest comments (bootstrap), for notifications
  version: 0, // bumped by every load(): screens reload their memories
  onThisDay: [], // "Ngày này năm xưa" groups (bootstrap)
  quizWaiting: 0, // questions waiting for me (bootstrap; the quiz tab keeps it in step)
  events: [],
  /** Couple quiz questions (both partners'), newest first. */
  quiz: [],
  /** Shop points ({ earned, spent, balance }) and items ({ id, kind, name, price, owned }). */
  shop: null,
  /** A shop item being tried (not bought, not saved): { item, theme }. */
  preview: null,
  invites: emptyInvites(),
  busy: false,
  error: '',
  toast: '',
  /** 'profile' right after registration, until the profile step is done or skipped. */
  onboarding: '',
  /** Show the "paired" celebration before entering the cabinet. */
  justPaired: false,
  /** Main app screen: { name, params }. */
  view: { name: 'cabinet', params: {} },
})

export const partner = computed(() => state.couple?.members.find(m => m.id !== state.me?.id) || null)

export function navigate(name, params = {}) {
  state.view = { name, params }
  window.scrollTo(0, 0)
  // These screens list jars/cabinets the partner may have just created on their phone.
  if (name === 'cabinet' || name === 'capture') refresh()
}

let toastTimer
export function toast(message) {
  state.toast = message
  clearTimeout(toastTimer)
  toastTimer = setTimeout(() => { state.toast = '' }, 2200)
}

/** Run an action with the shared busy/error state. Returns true on success. */
export async function run(action) {
  if (state.busy) return false
  state.busy = true
  state.error = ''
  try {
    await action()
    return true
  } catch (error) {
    if (error.status === 401) signOutLocally()
    state.error = error.message
    return false
  } finally {
    state.busy = false
  }
}

// The couple's data in one request (backend common/bootstrap.py), with the CDN cookies set alongside
// (mediaAccess: before any <img>/<video> asks for a photo; renewed every few hours). Memories aren't all
// loaded: each screen fetches what it shows (memories.js) and refreshes when `version` changes.
export async function load() {
  const [data] = await Promise.all([api('bootstrap/?memories=recent'), mediaAccess()])
  state.me = data.me
  state.couple = data.couple
  if (state.couple) {
    ;({ cabinets: state.cabinets, jars: state.jars, events: state.events, shop: state.shop } = data) // quiz: loaded by the quiz tab
    state.recentMemories = data.recent_memories || []
    state.onThisDay = data.on_this_day || []
    state.quizWaiting = data.quiz_waiting || 0
    state.recentComments = data.recent_comments || []
  } else {
    state.invites = data.invites
  }
  state.version++
}

/**
 * Quietly re-fetch the couple's data so changes made by the partner show up without a reload.
 * Skipped while an action is running (its own load() follows) and never shows the busy state.
 */
let refreshing = false
export async function refresh() {
  if (!state.token || !state.me || !state.couple || state.busy || refreshing) return
  refreshing = true
  try {
    await load()
  } catch (error) {
    if (error.status === 401) signOutLocally()
  } finally {
    refreshing = false
  }
}

/**
 * Cheap check used while waiting to be paired: one request for the invitations, and a
 * full load() only when something changed that may mean we are now a couple.
 */
export async function refreshPairing() {
  const before = state.invites
  const invites = await api('couple-invitations/')
  const sentGone = before.sent.some(s => !invites.sent.some(i => i.id === s.id))
  state.invites = invites
  if (sentGone) await load() // our invitation was accepted (or declined/expired)
}

export async function signIn(token) {
  setToken(token)
  state.token = token
  await load()
}

function signOutLocally() {
  setToken('')
  clearPhotos()
  Object.assign(state, { token: '', me: null, couple: null, cabinets: [], jars: [], recentMemories: [], recentComments: [], onThisDay: [], quizWaiting: 0, events: [], quiz: [], shop: null, preview: null, invites: emptyInvites(), onboarding: '', justPaired: false, view: { name: 'cabinet', params: {} } })
}

// Signing out (or in as someone else) in another tab applies here too.
window.addEventListener('storage', event => {
  if (event.key !== TOKEN_KEY || event.newValue === state.token) return
  if (!event.newValue) signOutLocally()
  else window.location.reload()
})

export async function signOut() {
  await run(async () => {
    await api('auth/logout/', { method: 'POST' })
    signOutLocally()
  })
}

/** The cabinet for a year, created on first use. */
export async function cabinetForYear(year) {
  let cabinet = state.cabinets.find(c => c.year === year)
  if (!cabinet) {
    cabinet = await api('cabinets/', { method: 'POST', body: { name: 'Tủ thương', year } })
    state.cabinets.push(cabinet)
  }
  return cabinet
}
