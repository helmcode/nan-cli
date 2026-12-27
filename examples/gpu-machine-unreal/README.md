# Capture an offscreen frame from a packaged Unreal application

This diagnostic example targets an offline Linux x86-64 build with Vulkan and
the Unreal console screenshot command enabled. It does not install an editor
or compile a source project. Compatibility depends on your build, its native
dependencies and the available GPU. This profile does not provide hardware
ray tracing. Start with a small scene that opens
without prompts. Use a project you have permission to share with an external
host. Keep credentials, private settings and signing keys out of the build.

1. Check `nan gpu machines capabilities --json` for `unreal-linux-v1` under
   `medium_storage.runtimes`. Use a fresh private directory named `scene`.
   Copy only this example's `main.py` and your archive named `build.zip` there.
   Do not run the launcher on your workstation.
2. Keep the whole packaged tree in the ZIP, including Engine dependencies and
   cooked content. The launcher expects one ELF at
   `Studio/Binaries/Linux/Studio` or the matching Linux Shipping or Development
   filename. Replace Studio with your project name. Parent folders are fine.
   No links, encrypted entries or special files. Keep the expanded build below
   3.5 GiB and 32,768 entries. It shares the 12 GiB memory budget through a
   4 GiB executable tmpfs in the sandbox. The separate 16 GiB work disk
   remains non-executable. The outer tar must fit in 4 GiB.
3. Review the project before upload and the quote before starting. Adjust the
   minutes for the size of your upload. Use the same storage profile for pack
   and quote. See [GPU Machines](../../README.md#gpu-machines) for recovery,
   pricing, retention and stop commands.

```bash
nan gpu machines pack ./scene --storage medium-v1 --out scene.tar --json
nan gpu machines upload scene.tar --sha256 REVIEWED_SHA256 --accept-external --json
nan gpu machines quote PROJECT_ID --minutes 120 --storage medium-v1 --runtime unreal-linux-v1 --json
```

Starting a machine spends credit. Only proceed with the approved maximum.

```bash
nan gpu machines start QUOTE_ID --max-micros APPROVED_MICROS --json
nan gpu machines wait MACHINE_ID --timeout 3h --json
nan gpu machines output MACHINE_ID --out capture.zip --json
unzip -p capture.zip result.json
```

The example starts the executable directly with `-RenderOffscreen` and
`-vulkan`, requests a screenshot, and waits up to 180 seconds. A completed
rental can contain a diagnostic report alone. Check `captured` in
`result.json` and inspect `frame.png` before treating it as success.
`engine.log` keeps up to 128 KiB from the process. Treat it as sensitive.
The host can alter results. Inspect files individually and never execute
downloaded files. For builds that disable console commands, use a project
that writes its own output and adapt the launcher to its capture path.
