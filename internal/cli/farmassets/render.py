"""Run inside headless Blender. Only publish completed, independent frames."""
import json
from pathlib import Path


def configure(bpy, spec):
    # In 4.5, packed=False omits packed resources from the returned paths.
    if bpy.data.libraries or any(bpy.utils.blend_paths(packed=False)):
        raise RuntimeError("Pack external resources and make linked data local")
    prefs = bpy.context.preferences.addons["cycles"].preferences
    prefs.compute_device_type = "CUDA"
    prefs.refresh_devices()
    for device in prefs.devices:
        device.use = device.type == "CUDA"
    if not any(d.use and d.type == "CUDA" for d in prefs.devices):
        raise RuntimeError("No CUDA device available")
    scene = bpy.context.scene
    scene.render.engine = "CYCLES"
    scene.cycles.device = "GPU"
    scene.cycles.samples = spec["samples"]
    scene.cycles.use_denoising = True
    scene.cycles.denoiser = "OPENIMAGEDENOISE"
    scene.cycles.denoising_use_gpu = False
    scene.render.use_persistent_data = True
    scene.render.resolution_x = spec["width"]
    scene.render.resolution_y = spec["height"]
    scene.render.resolution_percentage = 100
    scene.render.use_border = False
    scene.render.use_stamp = False
    scene.render.use_multiview = False
    scene.render.use_sequencer = False
    scene.render.image_settings.file_format = "PNG"
    scene.render.image_settings.color_mode = "RGB"
    scene.render.image_settings.color_depth = "8"
    scene.render.use_file_extension = True
    return scene


def render():
    import bpy
    spec = json.loads(Path("range.json").read_bytes())
    source = str(Path("scene.blend").resolve())
    if "FINISHED" not in bpy.ops.wm.open_mainfile(filepath=source, load_ui=False, use_scripts=False):
        raise RuntimeError("Could not load scene")
    scene = configure(bpy, spec)
    pending = Path("/tmp/pending.png")
    for frame in spec["frames"]:
        scene.frame_set(frame)
        scene.render.filepath = str(pending)
        if "FINISHED" not in bpy.ops.render.render(write_still=True):
            raise RuntimeError("Render cancelled")
        pending.replace(f"/tmp/frame-{frame:06d}.png")


if __name__ == "__main__":
    render()
