#!/bin/sh
# Standing reuse root for the `msb` suites (`make test-msb`), which cache the
# multi-GB runner images here. /opt is root-owned, so the startup hook runs this
# as root (root: true) and hands the directory to the sandbox user, which the
# suite runs as.
install -d -o dev -g dev -m 0755 /opt/asb-reuse
