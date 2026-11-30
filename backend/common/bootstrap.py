"""GET /api/bootstrap/: everything the app loads when it opens, in one request instead of eight.

Each part comes from the same list view the app used to call on its own (same querysets, prefetches and
serializers), so the data is identical: {me, couple, cabinets, jars, events, quiz, shop, recent_comments (the
latest 20, for notifications)} plus, with ?memories=recent (the current app), recent_memories (the latest 20
added, compact) and otherwise (apps from before) every memory as `memories`; or
{me, couple: null, invites} while not paired yet.
"""
from django.db.models import Count
from rest_framework.decorators import api_view
from rest_framework.response import Response
from users.serializers.user_serializers import UserSerializer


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
        view = MemoryViewSet(request=request, format_kwarg=None, action='retrieve', kwargs={})
        latest = view.get_queryset().prefetch_related(None).prefetch_related('photos', 'reactions').annotate(comment_count=Count('comments', distinct=True)).order_by('-created_at', '-id')[:20]
        memories = {'recent_memories': MemoryListSerializer(latest, many=True, context=view.get_serializer_context()).data}
    else:  # apps from before: every memory
        memories = {'memories': _list(MemoryViewSet, request)}
    return Response({
        'me': me,
        'couple': couples[0] if couples else None,
        'cabinets': _list(CabinetViewSet, request),
        'jars': _list(JarViewSet, request),
        **memories,
        'events': _list(EventViewSet, request),
        'quiz': _list(QuestionViewSet, request),
        'shop': shop_state(couple),
        'recent_comments': RecentCommentSerializer(recent, many=True).data,  # for the notifications
    })
