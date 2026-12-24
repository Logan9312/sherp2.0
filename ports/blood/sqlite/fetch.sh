#!/bin/sh
set -eu
cd "$(dirname "$0")"
name=sqlite-amalgamation-3550000
curl -fsSLO "https://www.sqlite.org/2026/$name.zip"
echo "c3408626159420e3096ff78825648787eb92e3e1250ecbae1ea096cfeb1fd782  $name.zip" | sha256sum -c -
python3 -m zipfile -e "$name.zip" .
mv "$name/sqlite3.c" "$name/sqlite3.h" .
rm -r "$name.zip" "$name"
