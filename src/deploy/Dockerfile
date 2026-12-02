FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Shanghai
COPY pingmon /app/pingmon
WORKDIR /app
ENTRYPOINT ["/app/pingmon"]
