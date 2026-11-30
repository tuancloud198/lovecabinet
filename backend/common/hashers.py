"""Password hashing: PBKDF2-SHA256 at 600,000 iterations (OWASP's current recommendation for PBKDF2-SHA256)
instead of Django 5.2's 1,000,000, which made sign-ups and password logins the app server's biggest CPU cost.
Same algorithm name, so existing hashes keep working; Django re-hashes them at this count on the next login."""
from django.contrib.auth.hashers import PBKDF2PasswordHasher as DjangoPBKDF2


class PBKDF2PasswordHasher(DjangoPBKDF2):
    iterations = 600_000
