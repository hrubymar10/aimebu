#!/bin/sh
set -eu

if [ -z "${SENTRY_AUTH_TOKEN:-}" ]; then
    echo '::notice::Sentry source map upload skipped: SENTRY_AUTH_TOKEN is empty'
    exit 0
fi

make upload-sourcemaps
