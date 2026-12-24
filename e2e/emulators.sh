#!/bin/sh
# Starts the storage emulators the e2e tests use, in Docker. Remove them with:
#   docker rm -f supacraft-e2e-s3 supacraft-e2e-azure supacraft-e2e-gcs
set -e

docker run -d --name supacraft-e2e-s3 -p 127.0.0.1:17070:7070 \
  ghcr.io/versity/versitygw:v1.12.0@sha256:6c597c8e9f7aa4ea25ebc1c414349949d1b385a08eac84705e1ec2a876bb8158 \
  --port :7070 --access supacraft --secret supacraft-secret posix --nometa /srv
docker run -d --name supacraft-e2e-azure -p 127.0.0.1:17000:10000 \
  mcr.microsoft.com/azure-storage/azurite:3.38.0@sha256:c26024d62bf4a5b88a40968afd217234c00e1fc9a4790dc6105d1ca7979f6eec \
  azurite-blob --blobHost 0.0.0.0 --inMemoryPersistence --skipApiVersionCheck
docker run -d --name supacraft-e2e-gcs -p 127.0.0.1:17443:4443 \
  fsouza/fake-gcs-server:1.56.1@sha256:797ce226d62f947c009dc40246b30cfb456b8473d8241407f9d6f2c04e4d69ef \
  -scheme http -port 4443 -backend memory -public-host 127.0.0.1:17443

# Any HTTP answer, an error status included, means the server is up.
for port in 17070 17000 17443; do
  curl -s -o /dev/null --retry 30 --retry-delay 1 --retry-all-errors --max-time 60 "http://127.0.0.1:$port/" || {
    echo "the emulator on port $port didn't start" >&2
    for c in s3 azure gcs; do docker logs "supacraft-e2e-$c" >&2; done
    exit 1
  }
done
