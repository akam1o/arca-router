#!/bin/sh
set -e

# Post-uninstall script
# Runs after package files are removed

# Always reload systemd
systemctl daemon-reload >/dev/null 2>&1 || true

# Check if this is uninstall or upgrade.
# RPM passes $1 = 0 (uninstall) / 1 (upgrade); DEB passes remove, purge, or upgrade.
if [ "$1" = "0" ] || [ "$1" = "remove" ]; then
    if command -v semodule >/dev/null 2>&1; then
        for module in arca-router-vpp arca-router-frr; do
            semodule -l 2>/dev/null | grep -qx "$module" && semodule -r "$module" >/dev/null 2>&1 || true
        done
    fi
    # Uninstall: provide cleanup information
    echo "=========================================="
    echo "ARCA Router has been uninstalled."
    echo ""
    echo "Note: Configuration files and logs have been preserved:"
    echo "  /etc/arca-router/"
    echo "  /var/log/arca-router/"
    echo ""
    echo "To completely remove all data, run:"
    echo "  rm -rf /etc/arca-router"
    echo "  rm -rf /var/log/arca-router"
    echo "  rm -rf /var/lib/arca-router"
    echo "=========================================="
fi
# For upgrade ($1 = 1), do nothing

exit 0
