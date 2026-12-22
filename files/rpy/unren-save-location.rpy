# UnRen Game-Local Save Directory
# Keeps desktop saves and persistent data inside game/saves.

python early:
    import os as _unren_os

    if not getattr(renpy, "mobile", False) and not getattr(renpy, "macapp", False) and not getattr(renpy, "emscripten", False):
        config.savedir = _unren_os.path.join(config.gamedir, "saves")

init 1101 python:
    if not getattr(renpy, "mobile", False) and not getattr(renpy, "macapp", False) and not getattr(renpy, "emscripten", False):
        config.save_directory = None
        config.extra_savedirs[:] = []
        config.has_sync = None
