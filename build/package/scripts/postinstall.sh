#!/bin/sh
set -e

# Post-installation script
# Runs after package files are installed

# Create arca-router user if not exists
if ! id arca-router >/dev/null 2>&1; then
    useradd --system --no-create-home \
        --home-dir /var/lib/arca-router \
        --shell /sbin/nologin \
        --comment "arca-router service user" \
        arca-router
fi

# Add arca-router to groups needed by the default v0.5 backends.
usermod -aG vpp arca-router 2>/dev/null || echo "Warning: vpp group not found. Ensure VPP is installed."
usermod -aG frrvty arca-router 2>/dev/null || echo "Warning: frrvty group not found. Ensure FRR is installed."
usermod -aG frr arca-router 2>/dev/null || echo "Warning: frr group not found. Ensure FRR is installed."

# Reload systemd to recognize new service
systemctl daemon-reload >/dev/null 2>&1 || true

# Ensure directory permissions
mkdir -p /var/lib/arca-router /var/log/arca-router
chown arca-router:arca-router /var/lib/arca-router || true
chown arca-router:arca-router /var/log/arca-router || true
chmod 0750 /var/lib/arca-router || true
chmod 0750 /var/log/arca-router || true

# arca-router treats vrrpd and bfdd as part of the standard appliance router daemon set.
# The FRR file backend replaces /etc/frr/frr.conf through a temporary
# file, so the frr group needs write and search access on /etc/frr. Debian's frr
# package keeps it at 0750 (Debian 12) or 0700 via dpkg-statoverride (Debian 13).
if [ -d /etc/frr ] && getent group frr >/dev/null 2>&1; then
    if command -v dpkg-statoverride >/dev/null 2>&1; then
        dpkg-statoverride --update --add --force-statoverride-add frr frr 0770 /etc/frr 2>/dev/null || true
    else
        chgrp frr /etc/frr && chmod 0770 /etc/frr || true
    fi
    if [ -f /etc/frr/frr.conf ]; then
        chgrp frr /etc/frr/frr.conf && chmod 0660 /etc/frr/frr.conf || true
    fi
fi

# SELinux context for log directory (RHEL 9)
if command -v semanage >/dev/null 2>&1 && command -v restorecon >/dev/null 2>&1; then
    semanage fcontext -a -t var_log_t "/var/log/arca-router(/.*)?" 2>/dev/null || true
    restorecon -R /var/log/arca-router 2>/dev/null || true
fi

# Verify VPP/FRR installation
if command -v systemctl >/dev/null 2>&1; then
    echo ""
    echo "Verifying VPP/FRR installation..."
    if ! systemctl list-unit-files 2>/dev/null | grep -q vpp.service; then
        echo "WARNING: VPP service not found. arca-router requires the VPP 26.10 release series"
        echo "Install VPP (Debian): https://packagecloud.io/fdio/2610"
        echo "Install VPP (RHEL): build VPP 26.10 RPMs from source, then sudo dnf install vpp vpp-plugins"
    fi
    if ! systemctl list-unit-files 2>/dev/null | grep -q frr.service; then
        echo "WARNING: FRR service not found. arca-router requires FRR 8.4+"
        echo "Install FRR: sudo apt install frr frr-pythontools (Debian) or sudo dnf install frr (RHEL)"
    fi
fi

# VPP's own VRRP plugin consumes VRRP adverts (IP protocol 112) and drops the
# ones for VRs it does not know, so FRR vrrpd on the LCP taps never hears its
# peers. Disable it in /etc/vpp/startup.conf unless the admin chose otherwise.
VPP_STARTUP_CONF=/etc/vpp/startup.conf
if [ -f "$VPP_STARTUP_CONF" ]; then
    if grep -Eq '^[[:space:]]*plugin[[:space:]]+vrrp_plugin\.so' "$VPP_STARTUP_CONF" ||
        grep -Eq '^[[:space:]]*plugin[[:space:]]+default[[:space:]]*\{[[:space:]]*disable' "$VPP_STARTUP_CONF"; then
        :
    elif grep -Eq '^[[:space:]]*plugins[[:space:]]*\{[[:space:]]*$' "$VPP_STARTUP_CONF"; then
        tmp="${VPP_STARTUP_CONF}.arca-tmp"
        awk 'done != 1 && /^[[:space:]]*plugins[[:space:]]*\{[[:space:]]*$/ { print; print "  # Added by arca-router: FRR vrrpd needs VRRP adverts punted to Linux"; print "  plugin vrrp_plugin.so { disable }"; done = 1; next } { print }' \
            "$VPP_STARTUP_CONF" > "$tmp" && cat "$tmp" > "$VPP_STARTUP_CONF"
        rm -f "$tmp"
        VPP_STARTUP_CHANGED=1
    elif grep -Eq '^[[:space:]]*plugins([[:space:]]|\{|$)' "$VPP_STARTUP_CONF"; then
        echo "WARNING: could not add 'plugin vrrp_plugin.so { disable }' to the plugins section of $VPP_STARTUP_CONF; add it manually for VRRP support."
    else
        {
            echo ""
            echo "# Added by arca-router: FRR vrrpd needs VRRP adverts punted to Linux"
            echo "plugins {"
            echo "  plugin vrrp_plugin.so { disable }"
            echo "}"
        } >> "$VPP_STARTUP_CONF"
        VPP_STARTUP_CHANGED=1
    fi
    if [ "${VPP_STARTUP_CHANGED:-0}" = "1" ]; then
        echo "NOTE: disabled VPP vrrp_plugin.so in $VPP_STARTUP_CONF for FRR VRRP; restart VPP (systemctl restart vpp) to apply it."
    fi
fi

# SELinux (RHEL family): load the permissions that the VPP and FRR policies
# lack for af_packet interfaces and VRRP. Each module needs its policy (vpp_t
# from vpp-selinux-policy, frr_t from the base policy) to be installed.
if command -v selinuxenabled >/dev/null 2>&1 && selinuxenabled && command -v semodule >/dev/null 2>&1; then
    for cil in /usr/share/arca-router/selinux/arca-router-*.cil; do
        [ -f "$cil" ] || continue
        if ! semodule -i "$cil" >/dev/null 2>&1; then
            echo "WARNING: could not load SELinux module $cil; once its VPP/FRR policy is installed, run: semodule -i $cil"
        fi
    done
fi

# NetworkManager must not manage the dataplane NICs either.
if [ -f /etc/NetworkManager/conf.d/90-arca-router.conf ] && command -v nmcli >/dev/null 2>&1; then
    systemctl reload NetworkManager >/dev/null 2>&1 || true
    echo "NOTE: add the NICs in /etc/arca-router/hardware.yaml to NetworkManager's unmanaged-devices (see /etc/NetworkManager/conf.d/90-arca-router.conf)."
fi

# Check required FRR daemon enablement.
for daemon in bgpd ospfd ospf6d; do
    if [ -f /etc/frr/daemons ] && ! grep -q "^${daemon}=yes" /etc/frr/daemons; then
        echo "WARNING: FRR ${daemon} is not enabled. Set ${daemon}=yes in /etc/frr/daemons."
    fi
done
if [ -f /etc/frr/daemons ] && ! grep -q '^vrrpd=yes' /etc/frr/daemons; then
    echo "WARNING: FRR vrrpd is not enabled. Set vrrpd=yes in /etc/frr/daemons for standard HA/VRRP support."
fi
if [ -f /etc/frr/daemons ] && ! grep -q '^bfdd=yes' /etc/frr/daemons; then
    echo "WARNING: FRR bfdd is not enabled. Set bfdd=yes in /etc/frr/daemons for BFD peer support."
fi

# Check VPP socket permissions (if VPP is running)
if [ -e /run/vpp/api.sock ]; then
    SOCK_GROUP=$(stat -c %G /run/vpp/api.sock 2>/dev/null || echo "unknown")
    if [ "$SOCK_GROUP" != "vpp" ]; then
        echo "WARNING: /run/vpp/api.sock group is $SOCK_GROUP (expected: vpp)"
        echo "Update /etc/vpp/startup.conf: unix { api-segment { gid vpp } }"
    fi
fi

# Check if this is initial install or upgrade.
# RPM passes $1 = 1 (install) / 2 (upgrade); DEB passes $1 = configure with the
# previously configured version in $2 (empty on initial install).
INSTALL_MODE=""
case "$1" in
    1) INSTALL_MODE=install ;;
    2) INSTALL_MODE=upgrade ;;
    configure)
        if [ -z "$2" ]; then
            INSTALL_MODE=install
        else
            INSTALL_MODE=upgrade
        fi
        ;;
esac

if [ "$INSTALL_MODE" = "install" ]; then
    # Initial installation
    echo ""
    echo "=========================================="
    echo "ARCA Router has been installed."
    echo ""
    echo "Prerequisites:"
    echo "- VPP 26.10 with linux-cp; enable lacp and acl for aggregation and firewall filters"
    echo "- FRR 8.4+ (bgpd, ospfd, ospf6d, vrrpd, bfdd enabled; frr-pythontools on Debian)"
    echo ""
    echo "Next steps:"
    echo "1. Copy example configs:"
    echo "   install -o root -g arca-router -m 0640 /etc/arca-router/arca-router.conf.example /etc/arca-router/arca-router.conf"
    echo "   install -o root -g arca-router -m 0640 /etc/arca-router/hardware.yaml.example /etc/arca-router/hardware.yaml"
    echo ""
    echo "2. Edit the configuration files"
    echo ""
    echo "3. Add CLI operator users to the arca-router group:"
    echo "   usermod -aG arca-router <admin-user>"
    echo "   # log out and back in before running arca as that user"
    echo ""
    echo "4. Ensure VPP/FRR are running and required FRR daemons are enabled:"
    echo "   grep -E '^(bgpd|ospfd|ospf6d|vrrpd|bfdd)=yes' /etc/frr/daemons"
    echo "   systemctl start vpp frr"
    echo ""
    echo "5. Enable and start arca-router:"
    echo "   systemctl enable arca-routerd"
    echo "   systemctl start arca-routerd"
    echo ""
    echo "6. Check status:"
    echo "   systemctl status arca-routerd"
    echo "   arca show configuration"
    echo "=========================================="
elif [ "$INSTALL_MODE" = "upgrade" ]; then
    # Upgrade
    echo "=========================================="
    echo "ARCA Router has been upgraded."
    echo ""
    echo "Please restart the service to apply changes:"
    echo "   systemctl restart arca-routerd"
    echo ""
    echo "Check status:"
    echo "   systemctl status arca-routerd"
    echo "=========================================="
fi

exit 0
