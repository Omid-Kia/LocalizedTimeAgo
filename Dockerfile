FROM alpine:3.21

ARG BUILD_DATE
ARG GIT_SHA
ARG GIT_TAG

LABEL org.opencontainers.image.created="${BUILD_DATE}" \
      org.opencontainers.image.revision="${GIT_SHA}" \
      org.opencontainers.image.version="${GIT_TAG}" \
      org.opencontainers.image.title="url-shortener" \
      org.opencontainers.image.source="https://gitlab.snapp.ir/omid.shahrakhaei/omid-onboarding-go"

ENV TZ="Asia/Tehran"

# WITH_GO installs a Go toolchain so the /bench page can compile and test model-written code.
ARG WITH_GO=true

RUN apk add --no-cache ca-certificates tzdata \
    && if [ "${WITH_GO}" = "true" ]; then apk add --no-cache go gcc musl-dev; fi \
    && adduser -D -H -u 10001 app

COPY omid-onboarding-go /usr/local/bin/onboarding

USER 10001
EXPOSE 8080
ENTRYPOINT ["onboarding"]
CMD ["serve"]
