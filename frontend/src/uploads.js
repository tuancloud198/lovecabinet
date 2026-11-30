// Photos and videos go from the phone straight to S3; the backend only signs (backend photos/uploads.py):
// 1. POST uploads/batch/ -> per file an upload id and presigned URL(s): one signed PUT for a file of at most
//    part_size (sent with the returned headers), else a URL per part (part_size bytes each)
// 2. PUT each part to S3, retried, keeping S3's ETag for it. All parts of all files share one pool of
//    MAX_IN_FLIGHT uploads: S3 speaks HTTP/1.1 and browsers open at most 6 connections per host.
// 3. POST uploads/complete/ with every file's ETags -> the photos (images get WebP copies a few seconds later)
// The file is sent as it is: no re-encoding on the phone.
import { api, ApiError } from '@/api.js'

const MAX_IN_FLIGHT = 6
const RETRIES = 3
const TYPES = { heic: 'image/heic', heif: 'image/heif', jpg: 'image/jpeg', jpeg: 'image/jpeg', png: 'image/png', webp: 'image/webp', mp4: 'video/mp4', m4v: 'video/mp4', mov: 'video/quicktime', webm: 'video/webm' }

/** The type to declare: browsers sometimes leave it empty (HEIC, some videos). */
export function contentTypeOf(file) {
  if (file.type) return file.type === 'image/jpg' ? 'image/jpeg' : file.type
  return TYPES[file.name.split('.').pop().toLowerCase()] || 'application/octet-stream'
}

// One part to S3; resolves with its ETag. An expired/invalid URL rejects with { expired: true }. headers: what
// the URL was signed with (a small file's single PUT is signed for its type and size; S3 refuses anything else).
function putPart(url, blob, onProgress, headers = {}) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('PUT', url)
    for (const [name, value] of Object.entries(headers)) xhr.setRequestHeader(name, value)
    xhr.upload.onprogress = event => onProgress(event.loaded)
    xhr.onload = () => {
      const etag = xhr.getResponseHeader('ETag')
      if (xhr.status >= 200 && xhr.status < 300 && etag) resolve(etag)
      else reject(Object.assign(new Error(`S3 ${xhr.status}`), { expired: xhr.status === 403 }))
    }
    xhr.onerror = () => reject(new Error('network'))
    xhr.send(blob)
  })
}

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))

// The shared pool: at most MAX_IN_FLIGHT part uploads at once, across every file being uploaded.
let inFlight = 0
const waiting = []
async function inPool(task) {
  while (inFlight >= MAX_IN_FLIGHT) await new Promise(resolve => waiting.push(resolve))
  inFlight++
  try {
    return await task()
  } finally {
    inFlight--
    waiting.shift()?.()
  }
}

// All parts of one started upload ({ id, part_size, parts }) through the pool; resolves with [{ number, etag }].
async function sendParts(file, upload, onProgress) {
  const { id, part_size: partSize } = upload
  const urls = new Map(upload.parts.map(p => [p.number, p.url]))
  const sent = new Map() // part number -> bytes sent, for the progress bar
  const report = () => onProgress?.(Math.min(1, [...sent.values()].reduce((a, b) => a + b, 0) / file.size))
  const etags = []
  async function sendPart(number) {
    const blob = file.slice((number - 1) * partSize, number * partSize)
    for (let attempt = 1; ; attempt++) {
      try {
        etags.push({ number, etag: await inPool(() => putPart(urls.get(number), blob, bytes => { sent.set(number, bytes); report() }, upload.headers)) })
        return
      } catch (error) {
        sent.set(number, 0)
        report()
        if (attempt >= RETRIES) throw new ApiError('Tải lên bị gián đoạn, vui lòng kiểm tra mạng và thử lại.', 0)
        if (error.expired) urls.set(number, (await api(`uploads/${id}/parts/`, { method: 'POST', body: { numbers: [number] } })).parts[0].url)
        await sleep(1000 * attempt)
      }
    }
  }
  await Promise.all([...urls.keys()].map(sendPart)) // the pool decides how many run at once
  return etags
}

const BATCH = 30 // files per start/complete request (the backend's limit)

/**
 * Upload several files: one request starts them all (uploads/batch/), their parts go to S3 through the
 * shared pool, one request finishes them (uploads/complete/). items: [{ file, memory?, location? }]
 * (memory: add to that memory now, else it waits for the memory to be saved with `uploads: [id]`;
 * location: { latitude, longitude, place }). onDone(index, photo) as each is saved (so a retry can skip
 * it); onProgress({ done, fraction }), fraction = share of all bytes sent. Every file is attempted; rejects
 * afterwards if any failed.
 */
export async function uploadAll(items, onDone, onProgress) {
  const totalBytes = items.reduce((sum, item) => sum + item.file.size, 0) || 1
  const fractions = items.map(() => 0)
  let done = 0
  const report = () => onProgress?.({ done, fraction: items.reduce((sum, item, i) => sum + fractions[i] * item.file.size, 0) / totalBytes })
  let firstError = null
  for (let from = 0; from < items.length; from += BATCH) {
    const group = items.slice(from, from + BATCH)
    const { uploads } = await api('uploads/batch/', {
      method: 'POST',
      body: { files: group.map(item => ({ content_type: contentTypeOf(item.file), size: item.file.size, ...(item.memory ? { memory: item.memory } : {}), ...(item.location ?? {}) })) },
    })
    const sent = await Promise.allSettled(group.map(async (item, k) => {
      const etags = await sendParts(item.file, uploads[k], f => { fractions[from + k] = f; report() })
      fractions[from + k] = 1
      done++
      report()
      return etags
    }))
    sent.forEach((r, k) => {
      if (r.status === 'rejected') {
        firstError ??= r.reason
        discardUpload(uploads[k].id) // don't leave half an upload behind
      }
    })
    const finished = sent.map((r, k) => ({ r, k })).filter(({ r }) => r.status === 'fulfilled')
    if (!finished.length) continue
    const { results } = await api('uploads/complete/', { method: 'POST', body: { uploads: finished.map(({ r, k }) => ({ id: uploads[k].id, parts: r.value })) } })
    results.forEach((result, n) => {
      if (result.photo) onDone?.(from + finished[n].k, result.photo)
      else firstError ??= new ApiError(result.error, 400)
    })
  }
  if (firstError) throw firstError
}

/** Upload one file (see uploadAll); resolves with the photo. */
export async function uploadFile(file, { memory, location } = {}, onProgress) {
  let photo = null
  await uploadAll([{ file, memory, location }], (_, saved) => { photo = saved }, ({ fraction }) => onProgress?.(fraction))
  return photo
}

/** Drop an upload that won't be saved (removed from the picker after it was sent). */
export const discardUpload = id => api(`uploads/${id}/`, { method: 'DELETE' }).catch(() => {})
