# lovecabinet-media (Lambda)

Makes WebP copies of every photo the app uploads, then tells the backend they're ready.

```
phone ──presigned multipart PUT──▶ S3 media/c<couple>/p/<id>.<ext>     (original, untouched)
S3 ObjectCreated (prefix media/) ──▶ this function
   └─ writes <id>.thumb.webp (400 px) · <id>.display.webp (1600 px) · <id>.full.webp (2560 px)
   └─ POST WEBHOOK_URL  {key, status: ready|failed, width, height}   signed HMAC-SHA256("<ts>.<body>")
```

- Node.js 22, arm64, 1024 MB, 60 s timeout. sharp (libvips, prebuilt) for JPEG/PNG/WebP; HEIC is decoded
  by libheif (WebAssembly, `heic-decode`) since sharp's prebuilt libvips has no HEVC decoder.
- Only keys matching `media/c<n>/p/<32 hex>.<jpg|jpeg|png|webp|heic|heif>` are processed, so its own `.webp`
  outputs (and older photos stored elsewhere) are skipped.
- A failed webhook makes the invocation fail, so S3 retries it (up to 2 more times).
- WebP copies have no metadata (no GPS); the original keeps its EXIF.

Deploy code changes: `./deploy.sh`

## AWS setup (done 2026-11-30, account 359949641662, ap-southeast-2)

| Resource | Setting |
|---|---|
| Bucket `lovecabinet-bucket` | Transfer Acceleration **on** (uploads use `lovecabinet-bucket.s3-accelerate.amazonaws.com`) |
| | CORS: `PUT` from `https://giothuong.io.vn`, `https://www.giothuong.io.vn`, any header, exposes `ETag`, max age 3600 |
| | Lifecycle `abort-incomplete-multipart-uploads`: after 1 day |
| | Notification `media-to-webp`: `s3:ObjectCreated:*`, prefix `media/` → this function |
| Role `EC2-SSM-Role` (app VM), inline `lovecabinet-s3-bucket-rw` | + `s3:AbortMultipartUpload`, `s3:ListMultipartUploadParts` (signs the upload URLs) |
| Role `lovecabinet-media-lambda` | `AWSLambdaBasicExecutionRole` + inline `media-read-write`: `s3:GetObject`, `s3:PutObject` on `lovecabinet-bucket/media/*` |
| Function `lovecabinet-media` | env `WEBHOOK_URL=https://giothuong.io.vn/api/internal/media-processed/`, `WEBHOOK_SECRET` (random; the backend's `MEDIA_WEBHOOK_SECRET` must match) |
| | resource policy `s3-lovecabinet-bucket`: `s3.amazonaws.com` may invoke, source `arn:aws:s3:::lovecabinet-bucket` |

Logs: CloudWatch `/aws/lambda/lovecabinet-media`.
