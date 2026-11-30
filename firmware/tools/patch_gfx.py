# PlatformIO pre-build script: give Seeed_GFX2's BUSY-pin wait a hook the firmware can replace.
#
# gfxWaitForPin() polls the panel's BUSY pin with delay(10) for the ~30 s of a refresh. The
# patch routes that delay through gfxIdleWait(), defined weak here (plain delay, so nothing
# changes without the firmware's version). The firmware's own gfxIdleWait() light-sleeps the
# chip between polls when it runs on battery with Wi-Fi off.
#
# Idempotent; if Seeed changes the file, the build warns and goes on without the hook.
Import("env")
import os

MARK = "/* eink-frame: gfxIdleWait hook */"
OLD = "        delay(pollIntervalMs);\n        yield();"
NEW = "        gfxIdleWait(pollIntervalMs);\n        yield();"
HOOK = MARK + "\n__attribute__((weak)) void gfxIdleWait(uint16_t ms) { delay(ms); }\n\ninline bool gfxWaitForPin("


def patch():
    root = os.path.join(env.subst("$PROJECT_LIBDEPS_DIR"), env.subst("$PIOENV"), "Seeed_GFX2", "src", "core", "Gpio.h")
    if not os.path.exists(root):
        print("patch_gfx: Seeed_GFX2 not installed yet; the next build patches it")
        return
    src = open(root, encoding="utf-8").read()
    if MARK in src:
        return
    if OLD not in src or "inline bool gfxWaitForPin(" not in src:
        print("patch_gfx: WARNING Seeed_GFX2 changed; panel waits stay plain delays (no light sleep)")
        return
    src = src.replace(OLD, NEW).replace("inline bool gfxWaitForPin(", HOOK, 1)
    open(root, "w", encoding="utf-8").write(src)
    print("patch_gfx: added the gfxIdleWait hook to Seeed_GFX2 core/Gpio.h")


patch()
