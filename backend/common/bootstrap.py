"""GET /api/bootstrap/: everything the app loads when it opens, in one request instead of eight.

Each part comes from the same list view the app used to call on its own (same querysets, prefetches and
serializers), so the data is identical: {me, couple, cabinets, jars, memories, events, quiz, shop}, or
{me, couple: null, invites} while not paired yet.
"""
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
    couples = _list(CoupleViewSet, request)
    return Response({
        'me': me,
        'couple': couples[0] if couples else None,
        'cabinets': _list(CabinetViewSet, request),
        'jars': _list(JarViewSet, request),
        'memories': _list(MemoryViewSet, request),
        'events': _list(EventViewSet, request),
        'quiz': _list(QuestionViewSet, request),
        'shop': shop_state(couple_for(request.user)),
    })
