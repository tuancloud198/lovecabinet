"""A small cache that lives for one request (e.g. "which couple is this user in", asked by several views of
GET /api/bootstrap/). Cleared at the start of every request, so nothing leaks between requests."""
from contextvars import ContextVar

_cache = ContextVar('request_cache', default=None)


def request_cache():
    """This request's dict, or a throwaway one outside a request (management commands, shell)."""
    cache = _cache.get()
    return cache if cache is not None else {}


class RequestCacheMiddleware:
    def __init__(self, get_response):
        self.get_response = get_response

    def __call__(self, request):
        token = _cache.set({})
        try:
            return self.get_response(request)
        finally:
            _cache.reset(token)
