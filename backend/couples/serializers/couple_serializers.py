from django.utils import timezone
from rest_framework import serializers
from users.serializers.user_serializers import UserSerializer
from couples.models import Couple
class CoupleSerializer(serializers.ModelSerializer):
    members = serializers.SerializerMethodField()
    memory_count = serializers.SerializerMethodField()
    first_memory_date = serializers.SerializerMethodField()
    last_memory_date = serializers.SerializerMethodField()
    last_memory_at = serializers.SerializerMethodField()
    quiz_streak = serializers.SerializerMethodField()
    quiz_max_streak = serializers.SerializerMethodField()
    points_today = serializers.SerializerMethodField()  # earned today, towards daily_points_limit
    daily_points_limit = serializers.SerializerMethodField()
    def validate_pet_type(self, value):
        # The dog is everyone's; other pets are bought in the shop (item 'pet_<type>'). Growth is shared.
        from shop.models import Purchase
        if value != 'dog' and self.instance and not Purchase.objects.filter(couple=self.instance, item_id=f'pet_{value}').exists():
            raise serializers.ValidationError('Hai bạn chưa có bạn nhỏ này, hãy ghé cửa hàng nhé.')
        return value
    def validate(self, attrs):
        met = attrs.get('met_on', getattr(self.instance, 'met_on', None))
        since = attrs.get('dating_since', getattr(self.instance, 'dating_since', None))
        today = timezone.localdate()
        if any(d and d > today for d in (met, since)):
            raise serializers.ValidationError('Ngày không được ở tương lai.')
        if met and since and since < met:
            raise serializers.ValidationError('Ngày yêu nhau phải sau ngày gặp nhau.')
        return attrs
    def _streaks(self, obj):
        from couples.models import current_streak
        return current_streak(obj)
    def _today_points(self, obj):
        if not hasattr(obj, '_today_points'):
            from couples.points import today_points
            obj._today_points = today_points(obj)
        return obj._today_points
    def get_points_today(self, obj):
        return self._today_points(obj)[0]
    def get_daily_points_limit(self, obj):
        return self._today_points(obj)[1]
    def get_quiz_streak(self, obj):
        return self._streaks(obj)[0]
    def get_quiz_max_streak(self, obj):
        return self._streaks(obj)[1]
    def get_members(self, obj):
        return UserSerializer([m.user for m in obj.memberships.select_related('user')], many=True).data
    def _memory_stats(self, obj):
        """Count, first/last day and the latest addition, in one query (the app no longer loads every memory)."""
        if not hasattr(obj, '_memory_stats'):
            from django.db.models import Count, Max, Min
            from memories.models import Memory
            obj._memory_stats = Memory.objects.filter(jar__cabinet__couple=obj).aggregate(count=Count('id'), first=Min('date'), last=Max('date'), last_added=Max('created_at'))
        return obj._memory_stats
    def get_memory_count(self, obj):
        return self._memory_stats(obj)['count']
    def get_first_memory_date(self, obj):
        return self._memory_stats(obj)['first']
    def get_last_memory_date(self, obj):
        return self._memory_stats(obj)['last']
    def get_last_memory_at(self, obj):  # the pet's mood
        return self._memory_stats(obj)['last_added']
    class Meta:
        model = Couple
        fields = ['id', 'name', 'met_on', 'dating_since', 'pet_name', 'pet_type', 'pet_mood', 'points_earned', 'points_spent', 'points_today', 'daily_points_limit', 'quiz_streak', 'quiz_max_streak', 'members', 'memory_count', 'first_memory_date', 'last_memory_date', 'last_memory_at']
        read_only_fields = ['points_earned', 'points_spent']
