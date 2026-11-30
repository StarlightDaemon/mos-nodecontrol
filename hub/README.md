# Hub repository template

This folder is a template for the separate, custom MOS Hub repository that lists this plugin. It is not used by the plugin itself.

To publish the plugin through a Hub, create a new repository with this layout and add its URL in MOS under Settings, System Configuration, MOS Hub Settings:

```text
maintainer.json
plugins/mos-nodecontrol.json
images/            optional icons
README.md
```

Adding the plugin to a Hub repository is a publication step and needs the maintainer's approval (see `AGENTS.md`). The format is described in the MOS documentation, "Creating Your Own MOS Hub Repository", and the notes in `docs/mos-platform-notes.md`.
