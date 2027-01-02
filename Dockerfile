# Builder
FROM golang:1.26.12-bookworm AS builder

WORKDIR /app

RUN apt-get update && apt-get install -y \
    libstdc++6 \
    libgcc-s1 \
    libgomp1 \
    libgfortran5 \
    ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=1 GOOS=linux go build -mod=readonly -o sentinel .

# Runner
FROM debian:bookworm-slim

WORKDIR /app

RUN apt-get update && apt-get install -y \
    tesseract-ocr tesseract-ocr-eng tesseract-ocr-spa \
    libstdc++6 \
    libgcc-s1 \
    libgomp1 \
    libgfortran5 \
    ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY --from=builder /app/sentinel .

COPY --from=builder /app/assets ./assets

COPY --from=builder /app/models ./models

COPY --from=builder /app/runtime ./runtime

CMD ["./sentinel"]
