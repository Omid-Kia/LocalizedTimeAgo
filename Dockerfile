# The binary comes from the compile stage; this image only packages it.
# For a local build use Dockerfile.local, which compiles from source.
FROM alpine:3.21
ARG BUILD_DATE
ARG GIT_SHA
ARG GIT_TAG
LABEL org.opencontainers.image.created="${BUILD_DATE}" \
      org.opencontainers.image.revision="${GIT_SHA}" \
      org.opencontainers.image.version="${GIT_TAG}"
RUN apk add --no-cache ca-certificates \
    && adduser -D -H -u 10001 app
COPY bin/onboarding /usr/local/bin/onboarding
# Numeric, not "app": Kubernetes cannot prove a username is non-root, so
# runAsNonRoot rejects the pod under OpenShift's restricted SCC.
USER 10001
EXPOSE 8080
ENTRYPOINT ["onboarding"]
CMD ["serve"]
