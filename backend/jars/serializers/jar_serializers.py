from rest_framework import serializers
from jars.models import Jar

class JarSerializer(serializers.ModelSerializer):
    # For the cabinet: how many memories, and the latest 6 memories' emojis (drawn inside the jar).
    memory_count = serializers.SerializerMethodField()
    emojis = serializers.SerializerMethodField()
    def get_memory_count(self, obj):
        return obj.memory_count if hasattr(obj, 'memory_count') else obj.memories.count()
    def get_emojis(self, obj):
        # One query for all the couple's jars (shared through the serializer context of a list).
        cache = self.context.setdefault('jar_emojis', {}) if self.context is not None else {}
        couple_id = obj.cabinet.couple_id
        if couple_id not in cache:
            from django.db.models import F, Window
            from django.db.models.functions import RowNumber
            from memories.models import Memory
            rows = (Memory.objects.filter(jar__cabinet__couple_id=couple_id)
                    .annotate(rank=Window(RowNumber(), partition_by=F('jar_id'), order_by=[F('date').desc(), F('id').desc()]))
                    .filter(rank__lte=6).order_by('jar_id', 'rank').values_list('jar_id', 'emoji'))
            by_jar = {}
            for jar_id, emoji in rows:
                by_jar.setdefault(jar_id, []).append(emoji)
            cache[couple_id] = by_jar
        return cache[couple_id].get(obj.pk, [])
    class Meta:
        model = Jar
        fields = ['id', 'cabinet', 'name', 'emoji', 'color', 'memory_count', 'emojis']
        read_only_fields = ['memory_count', 'emojis']
