FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    DATABASE_PATH=/app/data/bot.db

WORKDIR /app

RUN mkdir -p /app/data

COPY requirements.txt /app/requirements.txt
RUN pip install --no-cache-dir -r /app/requirements.txt

COPY app /app/app

VOLUME ["/app/data"]

HEALTHCHECK --interval=60s --timeout=10s --start-period=15s --retries=3 \
    CMD python -c "import os, sqlite3; p=os.getenv('DATABASE_PATH','/app/data/bot.db'); conn=sqlite3.connect(p); conn.execute('SELECT 1'); conn.close()" || exit 1

CMD ["python", "-m", "app.main"]
