FROM scratch
COPY rootfs/ /
COPY --chown=102:104 data/ /var/lib/pgdata/
ENV LD_LIBRARY_PATH=/usr/local/lib PATH=/usr/lib/postgresql/16/bin:/usr/bin:/bin LC_ALL=C.UTF-8
USER 102:104
VOLUME /var/lib/pgdata
EXPOSE 5432
ENTRYPOINT ["/entry.sh"]
