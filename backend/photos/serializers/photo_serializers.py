import io
import logging
import warnings
from django.core.files.uploadedfile import InMemoryUploadedFile
from PIL import Image, ImageOps, UnidentifiedImageError
from pillow_heif import register_heif_opener
from rest_framework import serializers
from photos.models import Photo

logger = logging.getLogger(__name__)
register_heif_opener()  # lets Pillow read HEIC/HEIF (iPhone photos)
MAX_UPLOAD_MB = 80  # full-size phone photos (HEIF, 48 MP, ProRAW-derived) can be large; browsers usually shrink them first
MAX_VIDEO_MB = 200
MAX_SIDE = 4096  # long edge of a converted HEIF photo
# MPO: a JPEG with extra embedded images (iPhone HDR gain map, the `AMPF` segment); browsers show it as a JPEG.
FORMATS = {'JPEG': 'image/jpeg', 'MPO': 'image/jpeg', 'PNG': 'image/png', 'WEBP': 'image/webp'}

# ISO-BMFF brands that are still images (HEIF/AVIF); any other `ftyp` file is treated as MP4/MOV video.
IMAGE_BRANDS = {b'heic', b'heix', b'heim', b'heis', b'hevc', b'hevx', b'mif1', b'msf1', b'avif', b'avis', b'crx '}

def video_type(header):
    """Content type of a video from its first bytes, or None if it isn't MP4, MOV or WebM."""
    if header[4:8] == b'ftyp':
        brand = header[8:12]
        if brand in IMAGE_BRANDS:
            return None
        return 'video/quicktime' if brand == b'qt  ' else 'video/mp4'
    if header[4:8] in (b'moov', b'mdat', b'wide', b'free', b'skip'):  # older QuickTime files without ftyp
        return 'video/quicktime'
    if header[:4] == b'\x1a\x45\xdf\xa3':  # EBML: WebM/Matroska
        return 'video/webm'
    return None

class PhotoSerializer(serializers.ModelSerializer):
    """A photo or video of a memory. Videos are played from `stream_url` (signed, supports seeking)."""
    url = serializers.SerializerMethodField()
    thumb_url = serializers.SerializerMethodField()
    display_url = serializers.SerializerMethodField()
    full_url = serializers.SerializerMethodField()
    kind = serializers.SerializerMethodField()
    stream_url = serializers.SerializerMethodField()
    # Photos come in three sizes: the original, ~400 px (thumb) for lists and ~1600 px (display) for the
    # memory page and replay. Videos have none (they play from stream_url). From the CDN (/media/…, signed
    # cookie) when it's on, else through the authenticated API.
    def get_url(self, obj):
        from photos import cdn
        return cdn.url(obj.object_key) or f'/api/photos/{obj.pk}/content/'
    def _sized(self, obj, size):
        from photos import cdn
        from photos.services import variant_key, variant_names
        if obj.content_type.startswith('video/'):
            return None
        if not obj.variants or size not in variant_names(obj):  # still processing (or failed): the original
            return self.get_url(obj)
        return cdn.url(variant_key(obj.object_key, size, obj.variant_ext)) or f'/api/photos/{obj.pk}/content/?size={size}'
    def get_thumb_url(self, obj):
        return self._sized(obj, 'thumb')
    def get_display_url(self, obj):
        return self._sized(obj, 'display')
    def get_full_url(self, obj):  # the full-screen viewer: a big WebP copy, or the original
        return self._sized(obj, 'full')
    def get_kind(self, obj):
        return 'video' if obj.content_type.startswith('video/') else 'image'
    def get_stream_url(self, obj):
        from photos.services import stream_url
        return stream_url(obj) if obj.content_type.startswith('video/') else None
    class Meta:
        model = Photo
        fields = ['id', 'memory', 'url', 'thumb_url', 'display_url', 'full_url', 'kind', 'status', 'content_type', 'stream_url', 'latitude', 'longitude', 'place']

class PhotoCompactSerializer(PhotoSerializer):
    """In memory lists (?compact=1): what lists, the map and replay show. The original's URL and the full-size
    copy come with the memory alone (GET /api/memories/<id>/, used by the full-screen viewer)."""
    class Meta(PhotoSerializer.Meta):
        fields = [f for f in PhotoSerializer.Meta.fields if f not in ('memory', 'url', 'full_url')]

def heif_to_jpeg(upload):
    """Most browsers can't display HEIC/HEIF, so store those photos as JPEG instead."""
    upload.seek(0)
    with Image.open(upload) as image:
        image = ImageOps.exif_transpose(image).convert('RGB')
        image.thumbnail((MAX_SIDE, MAX_SIDE), Image.Resampling.LANCZOS)
        buffer = io.BytesIO()
        image.save(buffer, 'JPEG', quality=88)
    name = (upload.name or 'photo').rsplit('.', 1)[0] + '.jpg'
    return InMemoryUploadedFile(buffer, 'file', name, 'image/jpeg', buffer.getbuffer().nbytes, None)

class StageSerializer(serializers.Serializer):
    file = serializers.FileField()
    # Where it was taken: the browser reads the GPS before re-encoding (which drops it); without it
    # the server reads the photo's own EXIF.
    latitude = serializers.FloatField(min_value=-90, max_value=90, required=False, allow_null=True)
    longitude = serializers.FloatField(min_value=-180, max_value=180, required=False, allow_null=True)
    place = serializers.CharField(max_length=120, required=False, allow_blank=True)
    def validate(self, attrs):
        lat, lon = attrs.get('latitude'), attrs.get('longitude')
        if (lat is None) != (lon is None):
            raise serializers.ValidationError('Vị trí cần cả vĩ độ và kinh độ.')
        if lat is None:
            attrs['latitude'], attrs['longitude'] = getattr(attrs['file'], 'gps', None) or (None, None)
        if attrs['latitude'] is None:
            attrs['place'] = ''
        return attrs
    def location(self):
        data = self.validated_data
        return {'latitude': data['latitude'], 'longitude': data['longitude'], 'place': data.get('place', '')}
    def validate_file(self, upload):
        header = upload.read(32)  # file signature: picks video vs image, logged when rejected
        upload.seek(0)
        kind = video_type(header)
        if kind:  # stored as-is; served with a fixed content type and nosniff
            if upload.size > MAX_VIDEO_MB * 1024 * 1024:
                raise serializers.ValidationError(f'Chọn video tối đa {MAX_VIDEO_MB} MB.')
            upload.content_type = kind
            return upload
        if upload.size > MAX_UPLOAD_MB * 1024 * 1024:
            raise serializers.ValidationError(f'Chọn ảnh tối đa {MAX_UPLOAD_MB} MB.')
        try:
            with warnings.catch_warnings():
                warnings.simplefilter('error', Image.DecompressionBombWarning)
                image = Image.open(upload)
                image.verify()  # must come right after open() and leaves the image unusable: reopen for GPS
                upload.seek(0)
                from photos.gps import gps_of_image
                with Image.open(upload) as reopened:
                    gps = gps_of_image(reopened)
                upload.seek(0)
                if image.format == 'HEIF':
                    upload = heif_to_jpeg(upload)
                else:
                    upload.content_type = FORMATS[image.format]
                upload.gps = gps
        except (UnidentifiedImageError, OSError, KeyError, ValueError, Image.DecompressionBombWarning, Image.DecompressionBombError) as error:
            logger.warning('Photo rejected: %r (name=%r, type=%r, size=%s, head=%r)', error, upload.name, upload.content_type, upload.size, header)
            raise serializers.ValidationError('Chỉ hỗ trợ ảnh JPEG, PNG, WebP, HEIC/HEIF và video MP4, MOV, WebM hợp lệ.')
        upload.seek(0)
        return upload

class UploadSerializer(StageSerializer):
    memory = serializers.IntegerField(min_value=1)


class UploadStartSerializer(serializers.Serializer):
    """Start a direct upload (photos/uploads.py): what the file is, and optionally the memory it's added to."""
    content_type = serializers.CharField(max_length=100)
    size = serializers.IntegerField(min_value=1)
    memory = serializers.IntegerField(min_value=1, required=False)
    latitude = serializers.FloatField(min_value=-90, max_value=90, required=False, allow_null=True)
    longitude = serializers.FloatField(min_value=-180, max_value=180, required=False, allow_null=True)
    place = serializers.CharField(max_length=120, required=False, allow_blank=True)
    def validate(self, attrs):
        lat, lon = attrs.get('latitude'), attrs.get('longitude')
        if (lat is None) != (lon is None):
            raise serializers.ValidationError('Vị trí cần cả vĩ độ và kinh độ.')
        return attrs
    def location(self):
        data = self.validated_data
        if data.get('latitude') is None:
            return {}
        return {'latitude': data['latitude'], 'longitude': data['longitude'], 'place': data.get('place', '')}

class UploadPartSerializer(serializers.Serializer):
    number = serializers.IntegerField(min_value=1, max_value=10000)
    etag = serializers.CharField(max_length=200)

class UploadCompleteSerializer(serializers.Serializer):
    parts = UploadPartSerializer(many=True, allow_empty=False, max_length=10000)


class UploadBatchSerializer(serializers.Serializer):
    files = UploadStartSerializer(many=True, allow_empty=False, max_length=30)

class UploadCompleteItemSerializer(serializers.Serializer):
    id = serializers.IntegerField(min_value=1)
    parts = UploadPartSerializer(many=True, allow_empty=False, max_length=10000)

class UploadCompleteBatchSerializer(serializers.Serializer):
    uploads = UploadCompleteItemSerializer(many=True, allow_empty=False, max_length=30)
