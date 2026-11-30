// Photos and videos go from the phone straight to S3; the backend only signs (backend photos/uploads.py):
// 1. POST uploads/ -> an upload id and a presigned URL per part (part_size bytes each; small photos = 1 part)
// 2. PUT each part to S3, retried, keeping S3's ETag for it. All parts of all files share one pool of
//    MAX_IN_FLIGHT uploads: S3 speaks HTTP/1.1 and browsers open at most 6 connections per host.
// 3. POST uploads/<id>/complete/ with the ETags -> the photo (images get WebP copies a few seconds later)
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

// One part to S3; resolves with its ETag. An expired/invalid URL rejects with { expired: true }.
function putPart(url, blob, onProgress) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('PUT', url)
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

/**
 * Upload one file. `memory`: add it to that memory now (else it waits for the memory to be saved with
 * `uploads: [id]`); `location`: { latitude, longitude, place } read from the photo. onProgress gets 0..1.
 * Resolves with the photo (as the API returns it).
 */
export async function uploadFile(file, { memory, location } = {}, onProgress) {
  const start = await api('uploads/', {
    method: 'POST',
    body: { content_type: contentTypeOf(file), size: file.size, ...(memory ? { memory } : {}), ...(location ?? {}) },
  })
  const { id, part_size: partSize } = start
  const urls = new Map(start.parts.map(p => [p.number, p.url]))
  const sent = new Map() // part number -> bytes sent, for the progress bar
  const report = () => onProgress?.(Math.min(1, [...sent.values()].reduce((a, b) => a + b, 0) / file.size))
  const etags = []

  async function sendPart(number) {
    const blob = file.slice((number - 1) * partSize, number * partSize)
    for (let attempt = 1; ; attempt++) {
      try {
        etags.push({ number, etag: await inPool(() => putPart(urls.get(number), blob, bytes => { sent.set(number, bytes); report() })) })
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

  try {
    await Promise.all([...urls.keys()].map(sendPart)) // the pool decides how many run at once
    return await api(`uploads/${id}/complete/`, { method: 'POST', body: { parts: etags } })
  } catch (error) {
    api(`uploads/${id}/`, { method: 'DELETE' }).catch(() => {}) // don't leave half an upload behind
    throw error
  }
}

/**
 * Upload several files at once (their parts share the pool). items: [{ file, memory?, location? }].
 * onDone(index, photo) as each finishes (so a retry can skip it); onProgress({ done, fraction }) with
 * fraction = share of all bytes sent. Every file is attempted; rejects afterwards if any failed.
 */
export async function uploadAll(items, onDone, onProgress) {
  const totalBytes = items.reduce((sum, item) => sum + item.file.size, 0) || 1
  const fractions = items.map(() => 0)
  let done = 0
  const report = () => onProgress?.({ done, fraction: items.reduce((sum, item, i) => sum + fractions[i] * item.file.size, 0) / totalBytes })
  const results = await Promise.allSettled(items.map(async (item, i) => {
    const photo = await uploadFile(item.file, item, f => { fractions[i] = f; report() })
    fractions[i] = 1
    done++
    report()
    onDone?.(i, photo)
    return photo
  }))
  const failed = results.find(r => r.status === 'rejected')
  if (failed) throw failed.reason
  return results.map(r => r.value)
}

/** Drop an upload that won't be saved (removed from the picker after it was sent). */
export const discardUpload = id => api(`uploads/${id}/`, { method: 'DELETE' }).catch(() => {})
