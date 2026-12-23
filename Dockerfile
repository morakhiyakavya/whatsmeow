FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY backend/go.mod backend/go.sum ./backend/
RUN go -C backend mod download
COPY . .
RUN CGO_ENABLED=0 go -C backend build -mod=readonly -tags netgo,timetzdata -trimpath -ldflags="-s -w" -o /venweb .

FROM scratch
WORKDIR /app
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /venweb ./venweb
COPY database/supabase-ca.crt ./database/supabase-ca.crt
USER 65532:65532
ENV PORT=8080 APP_ENV=production ALLOW_PASSWORD_LOGIN=false VENWEB_EDITION=combined
EXPOSE 8080
ENTRYPOINT ["/app/venweb"]
