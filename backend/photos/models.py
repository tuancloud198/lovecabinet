from django.core.validators import MaxValueValidator, MinValueValidator
from django.db import models
from common.models import Timestamped
class Photo(Timestamped):
    """A photo or video of a memory. Uploaded by the browser straight to S3 (photos/uploads.py): it exists from
    the start of the upload, without a memory until the memory is saved (or with one when adding to it)."""
    STATUSES = [('uploading', 'Đang tải lên'), ('processing', 'Đang xử lý'), ('ready', 'Sẵn sàng'), ('failed', 'Lỗi xử lý')]
    memory = models.ForeignKey('memories.Memory', on_delete=models.CASCADE, related_name='photos', null=True, blank=True)
    uploaded_by = models.ForeignKey('users.User', on_delete=models.SET_NULL, null=True, blank=True, related_name='uploads')
    # uploading (parts going to S3) -> processing (images: the Lambda makes WebP copies) -> ready | failed
    status = models.CharField(max_length=12, choices=STATUSES, default='ready')
    upload_id = models.CharField(max_length=300, blank=True)  # S3 multipart upload, while uploading ('' = one signed PUT)
    size = models.BigIntegerField(null=True, blank=True)  # bytes, as declared when the upload started
    object_key = models.CharField(max_length=500, unique=True)
    content_type = models.CharField(max_length=100)
    # Where this photo/video was taken (its own GPS). A memory can span several places; items without
    # their own location count as being at the memory's location.
    latitude = models.FloatField(null=True, blank=True, validators=[MinValueValidator(-90), MaxValueValidator(90)])
    longitude = models.FloatField(null=True, blank=True, validators=[MinValueValidator(-180), MaxValueValidator(180)])
    place = models.CharField(max_length=120, blank=True)
    # Smaller copies next to the original, photos only: older ones {name}.thumb.jpg / .display.jpg (made by
    # the backend), newer ones {name}.thumb.webp / .display.webp / .full.webp (made by the Lambda).
    variants = models.BooleanField(default=False)
    variant_ext = models.CharField(max_length=5, default='jpg')
    width = models.PositiveIntegerField(null=True, blank=True)  # of the .full copy, when known
    height = models.PositiveIntegerField(null=True, blank=True)
