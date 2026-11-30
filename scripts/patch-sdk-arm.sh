#!/bin/sh
# Patch upstream oapi-sdk-go v3 for 32-bit targets (linux/arm):
# service/drive/v1/api_ext.go uses math.MaxInt64 as an int, which overflows on
# 32-bit. Replace with the platform max int and drop the unused math import.
# This script must NEVER fail the build: if anything is off, skip patching.
set +e

go mod download github.com/larksuite/oapi-sdk-go/v3 >/dev/null 2>&1
MODDIR=$(go list -m -f '{{.Dir}}' github.com/larksuite/oapi-sdk-go/v3 2>/dev/null)
if [ -z "$MODDIR" ] || [ ! -d "$MODDIR" ]; then
  echo "sdk arm patch: module dir not found, skipping"
  exit 0
fi
F="$MODDIR/service/drive/v1/api_ext.go"
if [ -f "$F" ] && grep -q 'math.MaxInt64' "$F"; then
  chmod +w "$F" 2>/dev/null
  sed -i 's/math\.MaxInt64/int(^uint(0) >> 1)/' "$F"
  if ! grep -q 'math\.' "$F"; then
    sed -i '/^[[:space:]]*"math"$/d' "$F"
  fi
  echo "patched $F for 32-bit build"
else
  echo "sdk arm patch: nothing to do"
fi
exit 0
