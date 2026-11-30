#!/bin/sh
# Patch upstream oapi-sdk-go v3 for 32-bit targets:
# service/drive/v1/api_ext.go uses math.MaxInt64 as an int, which overflows on
# GOARCH=arm (32-bit). Replace it with the platform's max int and drop the
# now-unused "math" import. No-op if the pattern is absent (upstream fixed).
set -e
MODDIR=$(go env GOMODCACHE)/github.com/larksuite/oapi-sdk-go/v3@v3.14.0
F="$MODDIR/service/drive/v1/api_ext.go"
if [ -f "$F" ] && grep -q 'limit: *math.MaxInt64' "$F"; then
  chmod +w "$F" 2>/dev/null || true
  sed -i 's/limit: *math.MaxInt64/limit:    int(\^uint(0) >> 1)/' "$F"
  sed -i '/^[[:space:]]*"math"$/d' "$F"
  echo "patched $F for 32-bit build"
else
  echo "sdk arm patch: nothing to do"
fi
