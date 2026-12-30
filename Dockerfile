# Penjaga FarGrip untuk NAS atau mesin Linux lain: menyalakan PC di rumah saat diminta dari jauh (README, "Penjaga di
# Linux"). Bukan hub. Pemakaian:
#   docker build -t fargrip-penjaga .
#   docker run -d --name fargrip-penjaga --network host --restart unless-stopped -v fargrip-penjaga:/data fargrip-penjaga
#   docker exec -i fargrip-penjaga fargrip-linux penjaga pasang '<tautan>'
# Tanpa buildx BUILDPLATFORM kosong; NAS ARM seperti itu memakai image yang dibuat di PC (README)
FROM --platform=${BUILDPLATFORM:-linux/amd64} golang:1.27 AS build
ARG TARGETARCH
ARG VERSION=dev
# go.mod boleh meminta versi Go yang lebih baru daripada image ini
ENV GOTOOLCHAIN=auto
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# GOARM=5: semua ARM 32-bit, seperti di build.sh
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH GOARM=5 go build -trimpath -ldflags "-s -w -X fargrip/internal/common.Version=$VERSION" -o /fargrip-linux . \
 && mkdir /data

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /fargrip-linux /usr/local/bin/fargrip-linux
COPY --from=build --chown=65532:65532 /data /data
USER 65532:65532
# data penjaga di /data/fargrip/penjaga.json
ENV XDG_CONFIG_HOME=/data
# supaya perintah pasang di log bisa langsung disalin (guardPairCmd)
ENV BD_PENJAGA_AWALAN="docker exec -i fargrip-penjaga "
VOLUME /data
CMD ["/usr/local/bin/fargrip-linux", "penjaga"]
