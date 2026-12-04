# The initrd of the microVM: a static busybox, /init (stage 1), the stage-2
# script and orc-guest. Exported as a newc cpio by build-init.sh.
# The build context holds orc-guest (a static binary built by the caller).
FROM alpine:3.22
RUN apk add --no-cache busybox-static
RUN mkdir -p /rootfs/bin /rootfs/orc /rootfs/proc /rootfs/sys /rootfs/dev \
      /rootfs/tmp /rootfs/ro /rootfs/data /rootfs/newroot \
    && cp /bin/busybox.static /rootfs/bin/busybox \
    && for a in $(/rootfs/bin/busybox --list); do ln -sf busybox "/rootfs/bin/$a"; done
# The applet links are relative: `busybox --install -s` would make them absolute
# (/rootfs/bin/busybox), a path the initrd does not have.
COPY init /rootfs/init
COPY stage2 /rootfs/orc/stage2
COPY orc-guest /rootfs/orc/orc-guest
RUN chmod +x /rootfs/init /rootfs/orc/stage2 /rootfs/orc/orc-guest
# Everything the initrd holds is under /rootfs; the final stage makes it the
# image's whole filesystem.
FROM scratch
COPY --from=0 /rootfs/ /
