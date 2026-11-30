"""GET /api/bootstrap/: everything the app loads when it opens, in one request instead of eight.

Each part comes from the same list view the app used to call on its own (same querysets, prefetches and
serializers), so the data is identical: {me, couple, cabinets, jars, events, shop, recent_comments (the latest
20, for notifications)} plus, with ?memories=recent (the current app), recent_memories (the latest 20
added, compact), on_this_day (memories from the same date in the past) and quiz_waiting (a count; the quiz tab
loads its questions), and otherwise (apps from before) every memory as `memories` and every question as `quiz`; or
{me, couple: null, invites} while not paired yet.
"""
from datetime import date, timedelta
from django.db.models import Count
from django.utils import timezone
from rest_framework.decorators import api_view
from rest_framework.response import Response
from users.serializers.user_serializers import UserSerializer


def _exact(year, month, day):
    """That date, or None when it doesn't exist (31/02, 29/02 outside leap years)."""
    try:
        return date(year, month, day)
    except ValueError:
        return None


def on_this_day_dates(today, first_day):
    """Dates for "on this day": a week ago, a month ago and the same day 1, 2, 3… years ago, back to the
    couple's first memory: [{kind: week|month|year, years, date}]."""
    month_ago = _exact(today.year - (today.month == 1), (today.month - 2) % 12 + 1, today.day)
    candidates = [{'kind': 'week', 'years': 0, 'date': today - timedelta(days=7)}, {'kind': 'month', 'years': 0, 'date': month_ago}]
    oldest = min(first_day.year, today.year) if first_day else today.year
    candidates += [{'kind': 'year', 'years': n, 'date': _exact(today.year - n, today.month, today.day)} for n in range(1, today.year - oldest + 1)]
    return [c for c in candidates if c['date']]


def _list(viewset_class, request):
    view = viewset_class(request=request, format_kwarg=None, action='list', kwargs={})
    return view.get_serializer(view.filter_queryset(view.get_queryset()), many=True).data


@api_view(['GET'])
def bootstrap(request):
    from couples.models import Membership
    me = UserSerializer(request.user).data
    if not Membership.objects.filter(user=request.user).exists():
        from couple_invitations.serializers.invitation_serializers import InvitationSerializer
        from couple_invitations.services import list_invitations
        received, sent = list_invitations(request.user)
        return Response({'me': me, 'couple': None, 'invites': {'received': InvitationSerializer(received, many=True).data, 'sent': InvitationSerializer(sent, many=True).data}})
    from cabinets.views import CabinetViewSet
    from common.services import couple_for
    from couples.views import CoupleViewSet
    from events.views import EventViewSet
    from jars.views import JarViewSet
    from memories.views import MemoryViewSet
    from quizzes.views import QuestionViewSet
    from shop.views import _state as shop_state
    from memories.models import Comment
    from memories.serializers.memory_serializers import RecentCommentSerializer
    couples = _list(CoupleViewSet, request)
    couple = couple_for(request.user)
    recent = Comment.objects.filter(memory__jar__cabinet__couple=couple).select_related('author').order_by('-created_at')[:20]
    if request.query_params.get('memories') == 'recent':  # the current app: each screen loads its own memories
        from memories.serializers.memory_serializers import MemoryListSerializer
        from quizzes.models import Question
        view = MemoryViewSet(request=request, format_kwarg=None, action='retrieve', kwargs={})
        compact = view.get_queryset().prefetch_related(None).prefetch_related('photos', 'reactions').annotate(comment_count=Count('comments', distinct=True))
        context = view.get_serializer_context()
        latest = compact.order_by('-created_at', '-id')[:20]
        first_day = couples[0]['first_memory_date'] if couples else None
        candidates = on_this_day_dates(timezone.localdate(), first_day)
        found = {}
        for memory in MemoryListSerializer(compact.filter(date__in=[c['date'] for c in candidates]).order_by('id'), many=True, context=context).data:
            found.setdefault(memory['date'], []).append(memory)
        memories = {
            'recent_memories': MemoryListSerializer(latest, many=True, context=context).data,
            # "Ngày này năm xưa" on the cabinet: the dates worked out here, only those with memories
            'on_this_day': [{**c, 'date': c['date'].isoformat(), 'memories': found[c['date'].isoformat()]} for c in candidates if c['date'].isoformat() in found],
            # The quiz tab loads its own questions; the nav only needs to know if one waits for this user
            'quiz_waiting': Question.objects.filter(couple=couple, answer__isnull=True).exclude(author=request.user).count(),
        }
        quiz = {}
    else:  # apps from before: every memory and question
        memories = {'memories': _list(MemoryViewSet, request)}
        quiz = {'quiz': _list(QuestionViewSet, request)}
    return Response({
        'me': me,
        'couple': couples[0] if couples else None,
        'cabinets': _list(CabinetViewSet, request),
        'jars': _list(JarViewSet, request),
        **memories,
        'events': _list(EventViewSet, request),
        **quiz,
        'shop': shop_state(couple),
        'recent_comments': RecentCommentSerializer(recent, many=True).data,  # for the notifications
    })
