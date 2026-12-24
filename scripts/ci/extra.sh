#!/bin/sh
set -eu
node --test scripts/ci/softphone.test.cjs
# A real browser: the Call link in a frame with the core's sandbox list.
node --test scripts/ci/call-link.browser.test.cjs
