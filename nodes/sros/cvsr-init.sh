#!/bin/sh
# Prepares the data interfaces of a containerlab nokia_cvsr node, then starts the cVSR
# entrypoint. The cVSR attaches the interfaces listed in values.cfg to its ports in order and
# stops with a fatal error when one of them does not exist.
#
# CLAB_CVSR_GAP_INTFS:  unlinked ports below the highest linked one, created as dummy interfaces
# CLAB_CVSR_LINK_INTFS: linked interfaces, attached by containerlab after the container starts

for i in $CLAB_CVSR_GAP_INTFS; do
    ip link show "$i" >/dev/null 2>&1 || ip link add "$i" type dummy
    ip link set "$i" up
done

TIMEOUT=300
for i in $CLAB_CVSR_LINK_INTFS; do
    while [ ! -e "/sys/class/net/$i" ]; do
        if [ "$TIMEOUT" -le 0 ]; then
            echo "Timeout waiting for interface $i, starting anyway"
            break 2
        fi
        sleep 1
        TIMEOUT=$((TIMEOUT - 1))
    done
done

exec /bin/tini -s /opt/nokia/entrypoint -- "$@"
