#!/bin/sh
set -eu
cd "$(dirname "$0")"
name=sqlite-autoconf-3550000
curl -fsSLO "https://www.sqlite.org/2026/$name.tar.gz"
echo "1d9c4569215c99f8e8e1c4a8aa405a89105de45bb1ce010a6bfba9dfa74049e8  $name.tar.gz" | sha256sum -c -
tar -xzf "$name.tar.gz" --strip-components=1 "$name/sqlite3.c" "$name/sqlite3.h"
rm "$name.tar.gz"
