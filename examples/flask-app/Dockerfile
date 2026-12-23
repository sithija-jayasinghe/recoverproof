FROM python:3.13-slim@sha256:608ead88b4be5e5f73e861b3fc7cc07076c9565a907051140a252e4d7be36534

WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir --require-hashes --only-binary :all: -r requirements.txt
COPY app.py .

RUN useradd --uid 1000 app && mkdir data && chown app data
USER app
EXPOSE 8000
# --preload changes the database once, not in every worker at the same time.
CMD ["gunicorn", "--bind", "0.0.0.0:8000", "--workers", "2", "--preload", "app:app"]
