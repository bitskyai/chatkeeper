#!/bin/sh
# Regenerates the illustration PNGs (help topics marked Illustration) from the
# HTML mocks in this folder. Needs a headless Chrome and Python with Pillow.
set -eu
cd "$(dirname "$0")"
CHROME=${CHROME:-google-chrome}
for f in invite_bot find_admin workflow_manifest workflow_new workflow_add_step workflow_outputs workflow_publish workflow_confirm builtin_mode builtin_trigger builtin_archive builtin_save_file builtin_notify builtin_delete; do
  "$CHROME" --headless --no-sandbox --disable-gpu --hide-scrollbars --window-size=904,470 --screenshot="/tmp/ck_$f.png" "file://$PWD/$f.html"
  "${PYTHON:-python3}" -I -c 'import sys
from PIL import Image, ImageChops
im = Image.open(sys.argv[1]).convert("RGB")
b = ImageChops.difference(im, Image.new("RGB", im.size, (255, 255, 255))).getbbox()
im.crop((0, 0, min(im.width, b[2] + 4), min(im.height, b[3] + 4))).quantize(colors=96).save(sys.argv[2], optimize=True)' "/tmp/ck_$f.png" "../$f.png"
done
