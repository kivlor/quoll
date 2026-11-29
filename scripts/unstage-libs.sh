#!/bin/sh
# Remove staged llama.cpp libs, keeping the committed placeholder.
set -eu
find embedded/lib -type f ! -name .gitkeep -delete
