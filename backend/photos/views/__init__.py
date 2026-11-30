import re
from botocore.exceptions import ClientError
from django.http import FileResponse, HttpResponse, HttpResponseForbidden, StreamingHttpResponse
from django.shortcuts import get_object_or_404
from django.http import JsonResponse
from django.views.decorators.csrf import csrf_exempt
from django.views.decorators.http import require_GET, require_POST
from rest_framework import viewsets
from rest_framework.decorators import action
from rest_framework.exceptions import ValidationError
from rest_framework.response import Response
from common.services import couple_for
from photos.models import Photo
from photos.serializers.photo_serializers import PhotoSerializer, StageSerializer, UploadBatchSerializer, UploadCompleteBatchSerializer, UploadCompleteSerializer, UploadSerializer, UploadStartSerializer
from photos.services import upload_photo, stage_photo, read_photo, read_range, delete_photo, valid_stream_signature
class PhotoViewSet(viewsets.GenericViewSet):
    serializer_class = PhotoSerializer
    def get_queryset(self):
        return Photo.objects.filter(memory__jar__cabinet__couple=couple_for(self.request.user))
    def create(self, request):
        serializer = UploadSerializer(data=request.data)
        serializer.is_valid(raise_exception=True)
        photo = upload_photo(request.user, serializer.validated_data['memory'], serializer.validated_data['file'], serializer.location())
        return Response(PhotoSerializer(photo).data, status=201)
    @action(detail=False, methods=['post'])
    def stage(self, request):
        """Upload a photo for a memory that isn't created yet; returns a token for `staged_photos`."""
        serializer = StageSerializer(data=request.data)
        serializer.is_valid(raise_exception=True)
        return Response({'token': stage_photo(request.user, serializer.validated_data['file'], serializer.location())}, status=201)
    @action(detail=False, methods=['post'])
    def access(self, request):
        """(Re)set the CDN cookies that let this browser load its couple's photos/videos (photos/cdn.py).
        The app calls it on every load, so they never expire while it's in use."""
        from couples.models import Membership
        from photos import cdn
        membership = Membership.objects.filter(user=request.user).first()
        response = Response({'cdn': cdn.enabled() and membership is not None})
        if response.data['cdn']:
            cdn.set_cookies(response, membership.couple_id)
        else:
            cdn.clear_cookies(response)
        return response
    @action(detail=True, methods=['get'])
    def content(self, request, pk=None):
        photo = self.get_object()
        body, content_type = read_photo(photo, request.query_params.get('size'))
        response = FileResponse(body, content_type=content_type)
        response['Cache-Control'] = 'private, max-age=31536000, immutable'  # a photo's bytes never change
        response['X-Content-Type-Options'] = 'nosniff'
        return response
    def destroy(self, request, pk=None):
        delete_photo(self.get_object())
        return Response(status=204)

RANGE = re.compile(r'^bytes=(\d+-\d*|-\d+)$')

@require_GET
def stream(request, pk):
    """Play a video: authorised by the signed link from PhotoSerializer.stream_url (a <video> can't
    send the API token) and supports Range requests so browsers can seek and stream."""
    if not valid_stream_signature(pk, request.GET.get('sig')):
        return HttpResponseForbidden()
    photo = get_object_or_404(Photo, pk=pk, content_type__startswith='video/')
    byte_range = request.headers.get('Range', '')
    try:
        obj = read_range(photo, byte_range if RANGE.match(byte_range) else None)
    except ClientError as error:
        if error.response.get('Error', {}).get('Code') == 'InvalidRange':
            return HttpResponse(status=416)
        raise
    partial = 'ContentRange' in obj
    response = StreamingHttpResponse(obj['Body'].iter_chunks(256 * 1024), status=206 if partial else 200, content_type=photo.content_type)
    response['Content-Length'] = obj['ContentLength']
    if partial:
        response['Content-Range'] = obj['ContentRange']
    response['Accept-Ranges'] = 'bytes'
    response['Cache-Control'] = 'private, max-age=3600'
    response['X-Content-Type-Options'] = 'nosniff'
    return response


class UploadViewSet(viewsets.GenericViewSet):
    """Direct uploads to S3 (photos/uploads.py): start (presigned part URLs), fresh part URLs, complete, abort.
    Only uploads by the requester's couple."""
    serializer_class = PhotoSerializer
    def get_queryset(self):
        return Photo.objects.filter(uploaded_by__membership__couple=couple_for(self.request.user))
    def create(self, request):
        from memories.models import Memory
        from photos.uploads import PART_SIZE, put_headers, start_upload
        serializer = UploadStartSerializer(data=request.data)
        serializer.is_valid(raise_exception=True)
        data = serializer.validated_data
        memory = get_object_or_404(Memory, pk=data['memory'], jar__cabinet__couple=couple_for(request.user)) if data.get('memory') else None
        photo, parts = start_upload(request.user, data['content_type'], data['size'], memory, serializer.location())
        return Response({'id': photo.pk, 'part_size': PART_SIZE, 'parts': parts, 'headers': put_headers(photo)}, status=201)
    @action(detail=False, methods=['post'])
    def batch(self, request):
        """Start several uploads in one request (a memory's photos): {files: [{content_type, size, memory?, latitude?,
        longitude?, place?}]} -> {uploads: [{id, part_size, parts}]} in the same order."""
        from memories.models import Memory
        from photos.uploads import PART_SIZE, put_headers, start_uploads
        serializer = UploadBatchSerializer(data=request.data)
        serializer.is_valid(raise_exception=True)
        items = serializer.validated_data['files']
        wanted = {f['memory'] for f in items if f.get('memory')}
        memories = {m.pk: m for m in Memory.objects.filter(pk__in=wanted, jar__cabinet__couple=couple_for(request.user))}
        if len(memories) != len(wanted):
            raise ValidationError('Không tìm thấy kỷ niệm.')
        files = []
        for data in items:
            location = {} if data.get('latitude') is None else {'latitude': data['latitude'], 'longitude': data['longitude'], 'place': data.get('place', '')}
            files.append({'content_type': data['content_type'], 'size': data['size'], 'memory': memories.get(data.get('memory')), 'location': location})
        started = start_uploads(request.user, files)
        return Response({'uploads': [{'id': photo.pk, 'part_size': PART_SIZE, 'parts': parts, 'headers': put_headers(photo)} for photo, parts in started]}, status=201)
    @action(detail=False, methods=['post'], url_path='complete')
    def complete_many(self, request):
        """Finish several uploads: {uploads: [{id, parts: [{number, etag}]}]} -> {results: [{id, photo} | {id, error}]}.
        Each one succeeds or fails on its own."""
        from photos.uploads import complete_uploads
        serializer = UploadCompleteBatchSerializer(data=request.data)
        serializer.is_valid(raise_exception=True)
        items = serializer.validated_data['uploads']
        photos = {p.pk: p for p in self.get_queryset().filter(pk__in=[i['id'] for i in items])}
        known = [(photos[i['id']], i['parts']) for i in items if i['id'] in photos]
        done = iter(complete_uploads(known))
        results = []
        for item in items:
            if item['id'] not in photos:
                results.append({'id': item['id'], 'error': 'Không tìm thấy tệp tải lên.'})
                continue
            photo, error = next(done)
            results.append({'id': item['id'], 'error': error} if error else {'id': item['id'], 'photo': PhotoSerializer(photo).data})
        return Response({'results': results})
    @action(detail=True, methods=['post'])
    def parts(self, request, pk=None):
        """Fresh URLs for some parts (the earlier ones expired during a long upload)."""
        from photos.uploads import part_urls
        photo = self.get_object()
        numbers = request.data.get('numbers')
        if photo.status != 'uploading' or not isinstance(numbers, list) or not numbers or len(numbers) > 10000 or not all(isinstance(n, int) and 1 <= n <= 10000 for n in numbers):
            raise ValidationError('Yêu cầu không hợp lệ.')
        return Response({'parts': part_urls(photo, numbers)})  # a single PUT: its one URL, re-signed
    @action(detail=True, methods=['post'])
    def complete(self, request, pk=None):
        from photos.uploads import complete_upload
        serializer = UploadCompleteSerializer(data=request.data)
        serializer.is_valid(raise_exception=True)
        photo = complete_upload(self.get_object(), serializer.validated_data['parts'])
        return Response(PhotoSerializer(photo).data)
    def destroy(self, request, pk=None):
        """Drop an upload that isn't part of a saved memory (removed before saving)."""
        from photos.uploads import abort_upload
        photo = self.get_object()
        if photo.memory_id:
            raise ValidationError('Ảnh này đã thuộc một kỷ niệm, xóa trong kỷ niệm nhé.')
        abort_upload(photo)
        return Response(status=204)


@csrf_exempt
@require_POST
def media_processed(request):
    """The media Lambda reports a photo's WebP copies (signed with MEDIA_WEBHOOK_SECRET)."""
    from photos.uploads import media_processed as record, parse_webhook, verify_webhook
    if not verify_webhook(request.body, request.headers.get('X-Media-Timestamp'), request.headers.get('X-Media-Signature')):
        return JsonResponse({'detail': 'invalid signature'}, status=403)
    data = parse_webhook(request.body)
    if data is None:
        return JsonResponse({'detail': 'invalid body'}, status=400)
    return JsonResponse({'ok': record(data)})
