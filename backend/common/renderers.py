"""JSON responses with orjson: several times faster than the standard library on big payloads (bootstrap)."""
import orjson
from django.utils.functional import Promise
from rest_framework.renderers import JSONRenderer


def _default(value):
    if isinstance(value, Promise):  # lazy translation strings in error messages
        return str(value)
    raise TypeError


class ORJSONRenderer(JSONRenderer):
    def render(self, data, accepted_media_type=None, renderer_context=None):
        if data is None:
            return b''
        return orjson.dumps(data, default=_default, option=orjson.OPT_NON_STR_KEYS)
