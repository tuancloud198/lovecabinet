# gunicorn settings (infra/backend/Dockerfile). Threaded workers: a request waiting on S3 or the database
# doesn't hold a whole worker. Tune with env vars; Postgres connections <= workers x threads.
import os

bind = '0.0.0.0:8000'
worker_class = 'gthread'
workers = int(os.environ.get('GUNICORN_WORKERS', '3'))
threads = int(os.environ.get('GUNICORN_THREADS', '8'))
timeout = 90
