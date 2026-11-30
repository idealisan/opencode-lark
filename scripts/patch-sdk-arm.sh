#!/bin/sh
# Patch upstream oapi-sdk-go v3 for 32-bit targets (linux/arm):
# service/drive/v1/api_ext.go uses math.MaxInt64 as an int, which overflows on
# 32-bit. Replace with platform max int and drop the unused math import.
# Must never fail the build.
set +e

go mod download github.com/larksuite/oapi-sdk-go/v3 >/dev/null 2>&1

MODCACHE=$(go env GOMODCACHE 2>/dev/null)
if [ -z "$MODCACHE" ]; then
  echo "sdk arm patch: no modcache, skipping"
  exit 0
fi

# Patch every matching api_ext.go under the larksuite oapi-sdk-go v3 cache.
COUNT=0
for F in "$MODCACHE"/github.com/larksuite/oapi-sdk-go/v3@*/service/drive/v1/api_ext.go; do
  [ -f "$F" ] || continue
  if grep -q 'math.MaxInt64' "$F"; then
    chmod +w "$F" 2>/dev/null
    sed -i 's/math\.MaxInt64/int(^uint(0) >> 1)/' "$F"
    if ! grep -q 'math\.' "$F"; then
      sed -i '/^[[:space:]]*"math"$/d' "$F"
    fi
    echo "patched $F"
    COUNT=$((COUNT+1))
  fi
done
if [ "$COUNT" -eq 0 ]; then
  echo "sdk arm patch: nothing to patch (already fixed or not downloaded)"
fi
exit 0
