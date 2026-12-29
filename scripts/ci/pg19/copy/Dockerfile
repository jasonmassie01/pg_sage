FROM pgvector/pgvector:pg19@sha256:982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837

ARG SOURCE
RUN set -eu; \
    case "$SOURCE" in 14|15|16|17|18) ;; *) exit 1 ;; esac; \
    echo 'create_main_cluster = false' >> /etc/postgresql-common/createcluster.conf; \
    apt-get update; \
    apt-get install -y --no-install-recommends "postgresql-$SOURCE"; \
    dpkg-query -W postgresql-19 "postgresql-$SOURCE"; \
    /usr/lib/postgresql/19/bin/pg_upgrade --version; \
    /usr/lib/postgresql/"$SOURCE"/bin/postgres --version

COPY physical-variant/ /opt/study/physical-variant/
RUN bash /opt/study/physical-variant/stage.sh "$SOURCE"
USER postgres
WORKDIR /var/lib/postgresql
ENTRYPOINT ["/usr/bin/sleep", "300"]
