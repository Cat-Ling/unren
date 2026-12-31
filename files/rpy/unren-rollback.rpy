# UnRen Rollback Enabler
# Rollback: scroll wheel, Page Up, Android Back

init 999 python:
    renpy.config.rollback_enabled = True
    renpy.config.hard_rollback_limit = 256
    renpy.config.rollback_length = 256

    def unren_noblock(*args, **kwargs):
        return

    renpy.block_rollback = unren_noblock

    try:
        rollback_keys = config.keymap.setdefault('rollback', [])
        for unren_key in ('K_PAGEUP', 'repeat_K_PAGEUP', 'anyrepeat_K_PAGEUP', 'anyrepeat_KP_PAGEUP', 'K_AC_BACK', 'mousedown_4'):
            if unren_key not in rollback_keys:
                rollback_keys.append(unren_key)
    except Exception:
        pass
