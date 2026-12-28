# Runner-local PG19 only. Build with scripts/ci/images as the context.
FROM pgvector/pgvector:pg19@sha256:982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837

# Record the resolved packages. The base pin does not pin the package repository.
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      postgresql-19-hypopg postgresql-19-pg-hint-plan postgresql-19-pgaudit; \
    dpkg-query -W "postgresql-19*"; \
    rm -rf /var/lib/apt/lists/*

COPY postgresql.ci.conf /usr/share/postgresql/postgresql.ci.conf
RUN cat /usr/share/postgresql/postgresql.ci.conf >> /usr/share/postgresql/postgresql.conf.sample
COPY initdb-ci.sql /docker-entrypoint-initdb.d/10-ci.sql
