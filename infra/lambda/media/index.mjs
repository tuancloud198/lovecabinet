// lovecabinet-media: makes WebP copies of each uploaded photo and tells the backend.
// Trigger: S3 "object created" under media/. Only originals uploaded by the app (media/c<couple>/p/<id>.<ext>)
// are processed, so the .webp files written here don't trigger it again.
// Env: WEBHOOK_URL (https://…/api/internal/media-processed/), WEBHOOK_SECRET (same as the backend's).
import { createHmac } from 'node:crypto'
import { GetObjectCommand, PutObjectCommand, S3Client } from '@aws-sdk/client-s3'
import sharp from 'sharp'
import decodeHeic from 'heic-decode'

const s3 = new S3Client({})
// Long edge in px: lists, the memory page, the full-screen viewer. Never enlarged.
const SIZES = { thumb: 400, display: 1600, full: 2560 }
const ORIGINAL = /^media\/c\d+\/p\/[0-9a-f]{32}\.(jpg|jpeg|png|webp|heic|heif)$/
sharp.cache(false) // one image per invocation: no point keeping decoded tiles around

export const handler = async (event) => {
  for (const record of event.Records ?? []) {
    const bucket = record.s3.bucket.name
    const key = decodeURIComponent(record.s3.object.key.replace(/\+/g, ' '))
    if (!ORIGINAL.test(key)) continue
    let result
    try {
      result = { key, status: 'ready', ...(await convert(bucket, key)) }
    } catch (error) {
      console.error('convert failed', key, error)
      result = { key, status: 'failed' }
    }
    await notify(result)
  }
}

async function convert(bucket, key) {
  const object = await s3.send(new GetObjectCommand({ Bucket: bucket, Key: key }))
  const input = Buffer.from(await object.Body.transformToByteArray())
  let image
  if (/\.(heic|heif)$/.test(key)) {
    // sharp's prebuilt libvips can't decode HEVC; libheif (WebAssembly) does, already upright.
    const { width, height, data } = await decodeHeic({ buffer: input })
    image = sharp(Buffer.from(data.buffer, data.byteOffset, data.byteLength), { raw: { width, height, channels: 4 } })
  } else {
    image = sharp(input, { failOn: 'none' }).rotate() // apply EXIF orientation
  }
  const base = key.replace(/\.[^.]+$/, '')
  const sizes = await Promise.all(Object.entries(SIZES).map(async ([name, side]) => {
    // WebP copies carry no metadata (no GPS); the original keeps it.
    const { data, info } = await image.clone()
      .resize(side, side, { fit: 'inside', withoutEnlargement: true })
      .webp({ quality: name === 'thumb' ? 72 : 80, effort: 4 })
      .toBuffer({ resolveWithObject: true })
    await s3.send(new PutObjectCommand({ Bucket: bucket, Key: `${base}.${name}.webp`, Body: data, ContentType: 'image/webp' }))
    return [name, [info.width, info.height]]
  }))
  const [width, height] = Object.fromEntries(sizes).full
  return { width, height }
}

// Signed so only this function can mark photos processed: HMAC-SHA256 of "<timestamp>.<body>".
async function notify(result) {
  const body = JSON.stringify(result)
  const timestamp = Math.floor(Date.now() / 1000).toString()
  const signature = createHmac('sha256', process.env.WEBHOOK_SECRET).update(`${timestamp}.${body}`).digest('hex')
  const response = await fetch(process.env.WEBHOOK_URL, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Media-Timestamp': timestamp, 'X-Media-Signature': signature },
    body,
    signal: AbortSignal.timeout(10000),
  })
  if (!response.ok) throw new Error(`webhook ${response.status} for ${result.key}`) // S3 retries the event
}
