from rest_framework.decorators import action
from rest_framework.exceptions import ValidationError
from rest_framework.response import Response
from common.api import ScopedViewSet
from memories.models import Memory
from django.db.models import Count
from memories.serializers.memory_serializers import MemoryListSerializer, MemorySerializer, CommentSerializer
from memories.services import save_memory, add_comment, toggle_reaction
def _int(value, name, low, high):
    try:
        number = int(value)
    except (TypeError, ValueError):
        raise ValidationError({name: 'Không hợp lệ.'})
    if not low <= number <= high:
        raise ValidationError({name: f'Từ {low} đến {high}.'})
    return number

def _date(value, name):
    from django.utils.dateparse import parse_date
    try:
        day = parse_date(value)
    except ValueError:
        day = None
    if not day:
        raise ValidationError({name: 'Ngày không hợp lệ (YYYY-MM-DD).'})
    return day

def filter_memories(queryset, params):
    """List filters, so each screen asks for what it shows instead of every memory:
    jar=<id> · from=/to=<date> · dates=<date,date,…> (on this day) · located=1 (has a place, or a photo has one)
    · ids=<id,id,…> · recent=<n> (the latest n added) · limit=<n>. Ordered newest date first."""
    from django.db.models import Q
    if params.get('jar'):
        queryset = queryset.filter(jar_id=_int(params['jar'], 'jar', 1, 2 ** 31))
    if params.get('from'):
        queryset = queryset.filter(date__gte=_date(params['from'], 'from'))
    if params.get('to'):
        queryset = queryset.filter(date__lte=_date(params['to'], 'to'))
    if params.get('dates'):
        days = [d for d in params['dates'].split(',') if d][:60]
        queryset = queryset.filter(date__in=[_date(d, 'dates') for d in days])
    if params.get('ids'):
        ids = [i for i in params['ids'].split(',') if i][:200]
        queryset = queryset.filter(pk__in=[_int(i, 'ids', 1, 2 ** 31) for i in ids])
    if params.get('located') == '1':
        queryset = queryset.filter(Q(latitude__isnull=False) | Q(photos__latitude__isnull=False)).distinct()
    if params.get('recent'):
        return queryset.order_by('-created_at', '-id')
    return queryset.order_by('-date', '-id')

class MemoryViewSet(ScopedViewSet):
    queryset = Memory.objects.select_related('author').prefetch_related('photos', 'comments__author', 'reactions')
    serializer_class = MemorySerializer
    scope = 'jar__cabinet__couple'
    def compact(self):
        return self.action == 'list' and self.request.query_params.get('compact') == '1'
    def get_queryset(self):
        queryset = super().get_queryset()
        if self.compact():  # comments only counted (MemoryListSerializer)
            queryset = queryset.prefetch_related(None).prefetch_related('photos', 'reactions').annotate(comment_count=Count('comments', distinct=True))
        if self.action == 'list':
            queryset = filter_memories(queryset, self.request.query_params)
        return queryset
    def get_serializer_class(self):
        return MemoryListSerializer if self.compact() else MemorySerializer
    def list(self, request, *args, **kwargs):
        queryset = self.filter_queryset(self.get_queryset())
        limit = request.query_params.get('limit') or request.query_params.get('recent')
        if limit:
            queryset = queryset[:_int(limit, 'limit', 1, 200)]
        return Response(self.get_serializer(queryset, many=True).data)
    @action(detail=True, methods=['post'])
    def comment(self, request, pk=None):
        memory = self.get_object()
        s = CommentSerializer(data=request.data)
        s.is_valid(raise_exception=True)
        add_comment(s, memory, request.user)
        return Response(s.data, status=201)
    @action(detail=True, methods=['post'])
    def react(self, request, pk=None):
        memory = self.get_object()
        return Response({'liked': toggle_reaction(memory, request.user)})
    def perform_create(self, serializer):
        save_memory(serializer, self.request.user)
    def perform_update(self, serializer):
        self.perform_create(serializer)
