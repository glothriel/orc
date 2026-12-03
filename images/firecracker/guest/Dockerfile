# The guest's root filesystem: Alpine with dockerd (docker:dind), git and
# orc-guest. Exported to ext4 by build.sh.
FROM docker:29-dind
RUN apk add --no-cache iproute2 curl git bash coreutils ca-certificates
COPY orc-init orc-guest /sbin/
RUN chmod +x /sbin/orc-init /sbin/orc-guest
