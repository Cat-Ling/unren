# UnRen Skip Unseen Text Enabler
# Skip unseen text: TAB (hold), CTRL (toggle)

init 999 python:
    _preferences.skip_unseen = True
    renpy.game.preferences.skip_unseen = True
    renpy.config.allow_skipping = True
    renpy.config.fast_skipping = True
