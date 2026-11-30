"""Uploads go from the browser straight to the bucket: the backend never handles the bytes.

1. start_upload: checks type and size, picks the key and returns presigned URLs. A file of at most PART_SIZE
   (nearly every photo) gets one presigned PUT, signed for its exact size and type, so S3 rejects anything
   else; a bigger one starts an S3 multipart upload with a URL per part.
2. The browser PUTs the parts to S3 (with S3_ACCELERATE, through the nearest AWS edge) and keeps their ETags.
3. complete_upload: finishes the multipart upload and checks the file really is what it said. Images then get
   WebP copies: the Lambda (infra/lambda/media, an S3 trigger) makes them and reports to media_processed(); with
   MEDIA_PROCESSING='inline' (local MinIO, tests) the backend makes them right away.

A photo uploaded before its memory exists has no memory until the memory is saved (attach_uploads). Uploads
never attached (the page was left) are removed after a day, the next time the couple uploads (cleanup_abandoned).
Keys: media/c<couple>/p/<random>.<ext>, inside the couple's CDN cookie folder and independent of jar and memory,
so saving a memory or moving it to another jar never copies objects.
"""
import hashlib
import hmac
import io
import json
import logging
import math
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from datetime import timedelta
import boto3
from botocore.config import Config
from botocore.exceptions import ClientError
from django.conf import settings
from django.utils import timezone
from rest_framework.exceptions import ValidationError
from common.services import couple_for
from photos.models import Photo
from photos.services import WEBP_VARIANTS, object_keys, storage, variant_key

logger = logging.getLogger(__name__)
PART_SIZE = 8 * 1024 * 1024  # S3 needs >= 5 MB for every part but the last
URL_EXPIRY = 3600  # seconds; the browser asks for fresh part URLs if a long upload outlives them
TYPES = {'image/jpeg': 'jpg', 'image/png': 'png', 'image/webp': 'webp', 'image/heic': 'heic', 'image/heif': 'heif',
         'video/mp4': 'mp4', 'video/quicktime': 'mov', 'video/webm': 'webm'}
MAX_MB = {'image': 80, 'video': 200}
ABANDONED_AFTER = timedelta(days=1)
MAX_BATCH = 30  # files per batch request (a memory holds up to 30)
S3_THREADS = 8  # the S3 calls of one batch request run in parallel

_signers = {}

def _signer():
    """S3 client for presigning, made once per process: the accelerate endpoint, the endpoint browsers can reach
    (local MinIO), or Amazon S3's regional endpoint (the old global one rejects these signatures for buckets
    outside us-east-1)."""
    accelerate = settings.S3_ACCELERATE
    endpoint = None if accelerate else (getattr(settings, 'MINIO_PUBLIC_ENDPOINT', None) or settings.MINIO_ENDPOINT or f'https://s3.{settings.MINIO_REGION}.amazonaws.com')
    key = (accelerate, endpoint, settings.MINIO_ACCESS_KEY, settings.MINIO_REGION)
    if key not in _signers:
        s3 = {'use_accelerate_endpoint': True} if accelerate else ({'addressing_style': 'virtual'} if endpoint.endswith('.amazonaws.com') else {})
        _signers[key] = boto3.client('s3', endpoint_url=endpoint, aws_access_key_id=settings.MINIO_ACCESS_KEY, aws_secret_access_key=settings.MINIO_SECRET_KEY,
                                     region_name=settings.MINIO_REGION, config=Config(signature_version='s3v4', s3=s3))
    return _signers[key]


def _parallel(fn, items):
    """fn over items, S3_THREADS at a time (for S3 calls only: fn must not use the database)."""
    if len(items) <= 1:
        return [fn(item) for item in items]
    with ThreadPoolExecutor(max_workers=min(S3_THREADS, len(items))) as pool:
        return list(pool.map(fn, items))


def _delete_objects(photo):
    client = storage()
    for key in object_keys(photo):
        client.delete_object(Bucket=settings.MINIO_BUCKET, Key=key)


def part_urls(photo, numbers, signer=None):
    signer = signer or _signer()
    if not photo.upload_id:  # one PUT: the browser must send exactly this size and type
        return [{'number': 1, 'url': signer.generate_presigned_url('put_object', ExpiresIn=URL_EXPIRY, Params={
            'Bucket': settings.MINIO_BUCKET, 'Key': photo.object_key, 'ContentType': photo.content_type, 'ContentLength': photo.size})}]
    return [{'number': n, 'url': signer.generate_presigned_url('upload_part', ExpiresIn=URL_EXPIRY, Params={
        'Bucket': settings.MINIO_BUCKET, 'Key': photo.object_key, 'UploadId': photo.upload_id, 'PartNumber': n})} for n in numbers]


def put_headers(photo):
    """Headers the browser must send with its PUT(s): the signed type for a single PUT, none for parts."""
    return {} if photo.upload_id else {'Content-Type': photo.content_type}


def _check(content_type, size):
    if content_type not in TYPES:
        raise ValidationError('Chỉ hỗ trợ ảnh JPEG, PNG, WebP, HEIC/HEIF và video MP4, MOV, WebM.')
    kind = content_type.split('/')[0]
    if not 0 < size <= MAX_MB[kind] * 1024 * 1024:
        raise ValidationError(f'Chọn {"video" if kind == "video" else "ảnh"} tối đa {MAX_MB[kind]} MB.')


def start_uploads(user, files):
    """Start several uploads at once. files: [{content_type, size, memory?, location?}], all checked first.
    Returns [(photo, parts)] in the same order."""
    couple = couple_for(user)
    if not 0 < len(files) <= MAX_BATCH:
        raise ValidationError(f'Tải lên tối đa {MAX_BATCH} tệp một lần.')
    for f in files:
        _check(f['content_type'], f['size'])
    cleanup_abandoned(couple)
    keys = [f'media/c{couple.pk}/p/{uuid.uuid4().hex}.{TYPES[f["content_type"]]}' for f in files]
    client = storage()
    # Only files bigger than one part need an S3 multipart upload (an S3 call each); small ones are one signed PUT.
    big = [(key, f) for key, f in zip(keys, files) if f['size'] > PART_SIZE]
    started = dict(zip((key for key, _ in big), _parallel(lambda kf: client.create_multipart_upload(Bucket=settings.MINIO_BUCKET, Key=kf[0], ContentType=kf[1]['content_type'])['UploadId'], big)))
    photos = Photo.objects.bulk_create([
        Photo(memory=f.get('memory'), uploaded_by=user, object_key=key, content_type=f['content_type'], status='uploading', upload_id=started.get(key, ''), size=f['size'], variant_ext='webp', **(f.get('location') or {}))
        for f, key in zip(files, keys)])
    signer = _signer()
    return [(photo, part_urls(photo, range(1, math.ceil(f['size'] / PART_SIZE) + 1), signer)) for photo, f in zip(photos, files)]


def start_upload(user, content_type, size, memory=None, location=None):
    """A new photo/video in 'uploading', with the presigned URLs for its parts: (photo, parts)."""
    return start_uploads(user, [{'content_type': content_type, 'size': size, 'memory': memory, 'location': location}])[0]


def _looks_like(content_type, head):
    """Does the file start like its type? (the browser's word for it isn't trusted)"""
    from photos.serializers.photo_serializers import IMAGE_BRANDS, video_type
    if content_type.startswith('video/'):
        return video_type(head) is not None
    if content_type == 'image/jpeg':
        return head[:3] == b'\xff\xd8\xff'
    if content_type == 'image/png':
        return head[:8] == b'\x89PNG\r\n\x1a\n'
    if content_type == 'image/webp':
        return head[:4] == b'RIFF' and head[8:12] == b'WEBP'
    return head[4:8] == b'ftyp' and head[8:12] in IMAGE_BRANDS  # HEIC/HEIF


BAD_FILE = 'Tệp không đúng định dạng hoặc quá lớn.'


def _finish_on_s3(item):
    """The S3 side of completing one upload (runs in a thread): None if fine, else the error to show."""
    photo, parts = item
    client = storage()
    try:
        if photo.upload_id:  # multipart: put the parts together (a single PUT is complete as soon as it's stored)
            client.complete_multipart_upload(Bucket=settings.MINIO_BUCKET, Key=photo.object_key, UploadId=photo.upload_id, MultipartUpload={'Parts': parts})
        # One read of the first 32 bytes: the file is there, its real size (Content-Range) and what it starts like.
        head = client.get_object(Bucket=settings.MINIO_BUCKET, Key=photo.object_key, Range='bytes=0-31')
    except ClientError as error:
        logger.warning('Complete failed for %s: %s', photo.object_key, error)
        return 'Tải lên chưa xong, thử lại nhé.'
    size = int(head.get('ContentRange', '/0').rsplit('/', 1)[-1] or 0)
    kind = photo.content_type.split('/')[0]
    wrong_size = size > MAX_MB[kind] * 1024 * 1024 or (not photo.upload_id and photo.size is not None and size != photo.size)
    if wrong_size or not _looks_like(photo.content_type, head['Body'].read()):
        logger.warning('Upload rejected: %s (%s, %s bytes)', photo.object_key, photo.content_type, size)
        _delete_objects(photo)
        return BAD_FILE
    return None


def complete_uploads(items):
    """Finish several uploads: items [(photo, parts [{number, etag}])]. Each succeeds or fails on its own; returns
    [(photo or None, error or None)] in order. Videos are ready; images go to 'processing' until their WebP
    copies exist. A single PUT is in S3 as soon as it's sent, so the Lambda can report 'ready'/'failed' before
    the app finishes the upload: finishing still checks the file and keeps the Lambda's status; finishing twice
    (a retried request) gives the photo again."""
    from django.db.models import Case, F, Value, When
    checked = []
    for photo, parts in items:
        try:
            parts = sorted(({'PartNumber': int(p['number']), 'ETag': str(p['etag'])} for p in parts), key=lambda p: p['PartNumber'])
        except (KeyError, TypeError, ValueError):
            checked.append((photo, None, 'Danh sách phần tải lên không hợp lệ.'))
            continue
        checked.append((photo, parts, None))
    todo = [(photo, parts) for photo, parts, error in checked if not error]
    s3_errors = dict(zip((photo.pk for photo, _ in todo), _parallel(_finish_on_s3, todo)))
    results, finished, bad = [], [], []
    for photo, parts, error in checked:
        error = error or s3_errors.get(photo.pk)
        if error:
            if error == BAD_FILE:
                bad.append(photo.pk)  # its objects are already gone
            results.append((None, error))
            continue
        finished.append(photo)
        results.append((photo, None))
    Photo.objects.filter(pk__in=bad).delete()
    if finished:  # one UPDATE; only uploads still 'uploading' change status (the Lambda's result, if first, stays)
        videos = [p.pk for p in finished if p.content_type.startswith('video/')]
        Photo.objects.filter(pk__in=[p.pk for p in finished]).update(upload_id='', status=Case(
            When(status='uploading', pk__in=videos, then=Value('ready')), When(status='uploading', then=Value('processing')), default=F('status')))
        fresh = {p.pk: p for p in Photo.objects.filter(pk__in=[p.pk for p in finished])}
        results = [(fresh.get(photo.pk), None) if photo else (photo, error) for photo, error in results]
        if settings.MEDIA_PROCESSING == 'inline':
            for photo in fresh.values():
                if photo.status == 'processing':
                    process_inline(photo)
    return results


def complete_upload(photo, parts):
    """Finish one upload (see complete_uploads); raises ValidationError if it failed."""
    done, error = complete_uploads([(photo, parts)])[0]
    if error:
        raise ValidationError(error)
    return done


def abort_upload(photo):
    """Drop an upload (removed before saving, or abandoned): the S3 multipart upload, any objects, the row."""
    if photo.upload_id:
        try:
            storage().abort_multipart_upload(Bucket=settings.MINIO_BUCKET, Key=photo.object_key, UploadId=photo.upload_id)
        except ClientError:
            pass  # already gone; the bucket's lifecycle rule cleans up the rest
    _delete_objects(photo)
    photo.delete()


def attach_uploads(memory, user, ids):
    """Give a newly saved memory its uploaded photos/videos (uploaded by either partner, not attached yet)."""
    if not ids:
        return
    couple = couple_for(user)
    photos = list(Photo.objects.filter(pk__in=ids, memory__isnull=True, uploaded_by__membership__couple=couple))
    if len(photos) != len(set(ids)) or any(p.status == 'uploading' for p in photos):
        raise ValidationError('Ảnh tải lên không hợp lệ hoặc chưa tải xong, vui lòng chọn lại ảnh.')
    Photo.objects.filter(pk__in=[p.pk for p in photos]).update(memory=memory)


def cleanup_abandoned(couple):
    """Remove the couple's uploads that never got a memory (older than ABANDONED_AFTER)."""
    cutoff = timezone.now() - ABANDONED_AFTER
    for photo in Photo.objects.filter(memory__isnull=True, uploaded_by__membership__couple=couple, created_at__lt=cutoff):
        abort_upload(photo)


def process_inline(photo):
    """Make the WebP copies here (what the Lambda does), for setups without it."""
    from PIL import Image, ImageOps
    import photos.serializers.photo_serializers  # noqa: F401  registers the HEIF opener
    client = storage()
    try:
        data = client.get_object(Bucket=settings.MINIO_BUCKET, Key=photo.object_key)['Body'].read()
        with Image.open(io.BytesIO(data)) as image:
            image = ImageOps.exif_transpose(image)
            image = image.convert('RGBA' if image.mode in ('RGBA', 'LA', 'P') else 'RGB')
            for name, side in WEBP_VARIANTS.items():
                copy = image.copy()
                copy.thumbnail((side, side), Image.Resampling.LANCZOS)
                buffer = io.BytesIO()
                copy.save(buffer, 'WEBP', quality=72 if name == 'thumb' else 80)
                buffer.seek(0)
                client.upload_fileobj(buffer, settings.MINIO_BUCKET, variant_key(photo.object_key, name, 'webp'), ExtraArgs={'ContentType': 'image/webp'})
            photo.width, photo.height = copy.size
        photo.variants, photo.status = True, 'ready'
    except Exception:
        logger.exception('Inline processing failed for %s', photo.object_key)
        photo.status = 'failed'
    photo.save(update_fields=['variants', 'status', 'width', 'height'])


def verify_webhook(body, timestamp, signature):
    """Is this a fresh request signed by the Lambda? HMAC-SHA256 of '<timestamp>.<body>' with the shared secret."""
    secret = settings.MEDIA_WEBHOOK_SECRET
    try:
        fresh = abs(time.time() - int(timestamp)) <= 300
    except (TypeError, ValueError):
        return False
    expected = hmac.new(secret.encode(), f'{timestamp}.'.encode() + body, hashlib.sha256).hexdigest()
    return bool(secret) and fresh and hmac.compare_digest(expected, signature or '')


def media_processed(data):
    """The Lambda's report for one original: {key, status: ready|failed, width, height}. False if the photo is
    gone (deleted meanwhile): the Lambda shouldn't retry for it either way."""
    photo = Photo.objects.filter(object_key=data.get('key')).first()
    if not photo:
        return False
    if data.get('status') == 'ready':
        photo.variants, photo.variant_ext, photo.status = True, 'webp', 'ready'
        photo.width, photo.height = data.get('width'), data.get('height')
    else:
        photo.status = 'failed'
    photo.save(update_fields=['variants', 'variant_ext', 'status', 'width', 'height'])
    return True


def parse_webhook(body):
    try:
        data = json.loads(body)
    except ValueError:
        return None
    return data if isinstance(data, dict) else None
