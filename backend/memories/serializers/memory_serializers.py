from rest_framework import serializers
from photos.serializers.photo_serializers import PhotoSerializer
from memories.models import Memory, Comment
class CommentSerializer(serializers.ModelSerializer):
    author_name = serializers.CharField(source='author.display_name', read_only=True)
    class Meta:
        model = Comment
        fields = ['id', 'text', 'author', 'author_name', 'created_at']
        read_only_fields = ['author']
class MemorySerializer(serializers.ModelSerializer):
    photos = PhotoSerializer(many=True, read_only=True)
    comments = CommentSerializer(many=True, read_only=True)
    comment_count = serializers.SerializerMethodField()
    likes = serializers.IntegerField(source='reactions.count', read_only=True)
    liked = serializers.SerializerMethodField()
    author_name = serializers.CharField(source='author.display_name', read_only=True)
    staged_photos = serializers.ListField(child=serializers.CharField(max_length=1000), write_only=True, required=False, max_length=30)
    uploads = serializers.ListField(child=serializers.IntegerField(min_value=1), write_only=True, required=False, max_length=30)  # photos/uploads.py
    def validate_staged_photos(self, tokens):
        from photos.services import read_staged
        return [read_staged(token, self.context['request'].user) for token in tokens]
    def validate(self, attrs):
        # A location is a latitude/longitude pair; clearing it also clears the place name.
        coords = [attrs.get(f, getattr(self.instance, f, None)) for f in ('latitude', 'longitude')]
        if (coords[0] is None) != (coords[1] is None):
            raise serializers.ValidationError('Vị trí cần cả vĩ độ và kinh độ.')
        if coords[0] is None and ('latitude' in attrs or 'longitude' in attrs):
            attrs['place'] = ''
        return attrs
    def get_comment_count(self, obj):
        return obj.comment_count if hasattr(obj, 'comment_count') else len(obj.comments.all())
    def get_liked(self, obj):
        # From the prefetched reactions (MemoryViewSet), not one query per memory.
        user_id = self.context['request'].user.id
        return any(r.author_id == user_id for r in obj.reactions.all())
    class Meta:
        model = Memory
        fields = ['id', 'jar', 'title', 'story', 'date', 'emoji', 'latitude', 'longitude', 'place', 'author', 'author_name', 'created_at', 'photos', 'comments', 'comment_count', 'likes', 'liked', 'staged_photos', 'uploads']
        read_only_fields = ['author', 'created_at']


class MemoryListSerializer(MemorySerializer):
    """The compact list (?compact=1, and bootstrap's recent memories): no comments, just how many, and lighter
    photos; a memory's comments and full photos come with it alone (GET /api/memories/<id>/)."""
    from photos.serializers.photo_serializers import PhotoCompactSerializer
    photos = PhotoCompactSerializer(many=True, read_only=True)
    class Meta(MemorySerializer.Meta):
        fields = [f for f in MemorySerializer.Meta.fields if f != 'comments']

class RecentCommentSerializer(CommentSerializer):
    """A comment with its memory: the latest few go to the app for its notifications."""
    class Meta(CommentSerializer.Meta):
        fields = CommentSerializer.Meta.fields + ['memory']
