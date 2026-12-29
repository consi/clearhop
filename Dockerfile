FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/clearhop ./cmd/clearhop && mkdir /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/clearhop /usr/local/bin/clearhop
COPY --from=build --chown=nonroot:nonroot /out/data /data
COPY LICENSE packaging/THIRD_PARTY.txt /usr/share/doc/clearhop/
ENV CLEARHOP_DATA=/data
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["clearhop"]
CMD ["web", "--listen", ":8080"]
