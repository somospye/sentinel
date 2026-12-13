"""Build local CLIP text prototypes once. Runtime uses Go/ORT only.
Run from repository root with uv run --python 3.12 scripts/prepare-moderation.py.
"""

# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = ["onnxruntime==1.23.2", "tokenizers==0.22.1", "numpy==2.3.5"]
# ///
import hashlib
import json
from pathlib import Path
import urllib.request

import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer

CLIP = "Xenova/clip-vit-base-patch32/resolve/6b7c523703ae26e39be4b03774966f8571c7f523/"
VIT = "onnx-community/vit-base-nsfw-detector-ONNX/resolve/4476830a1258e8ae7e9e2899d0df97da9152ec0c/"
ROOT = Path("models")


def fetch(url, digest, name=None):
    path = ROOT / name if name else None
    if path and path.exists():
        data = path.read_bytes()
    else:
        with urllib.request.urlopen(
            "https://huggingface.co/" + url, timeout=120
        ) as response:
            data = response.read(100_000_000)
    if hashlib.sha256(data).hexdigest() != digest:
        raise ValueError(f"Unexpected SHA256: {name or url}; refusing to overwrite")
    if path and not path.exists():
        with path.open("xb") as dest:
            dest.write(data)
    return data


# Negative controls are part of the comparison, not a guarantee of safety.
LABELS = {
    "neutral": [
        "an ordinary everyday photo",
        "a screenshot of a chat or computer program",
        "a harmless illustration or meme",
        "food, sports or a landscape",
    ],
    "sensitive": [
        "a disturbing horror scene",
        "a frightening or disturbing illustration",
    ],
    "violence": ["a scene of physical violence", "a photograph of a violent fight"],
    "gore": [
        "graphic gore and severe injury",
        "a photograph of graphic bloody injuries",
    ],
}


def main():
    ROOT.mkdir(exist_ok=True)
    fetch(
        VIT + "onnx/model_quantized.onnx",
        "bb18e3c74ec5da07c6f82d7ea08edf7a0b04ea6a6e36f28baf2c2cfa7b3c4039",
        "vit_nsfw.onnx",
    )
    fetch(
        CLIP + "onnx/vision_model_quantized.onnx",
        "583fd1110a514667812fee7d684952aaf82a99b959760c8d7dca7e0ab9839299",
        "clip_safety.onnx",
    )
    tokenizer = Tokenizer.from_str(
        fetch(
            CLIP + "tokenizer.json",
            "f7f3b7af117d467b58374797691a6438d3e6b9e9cef800dfd5dced7f697a90cd",
        ).decode()
    )
    model = ort.InferenceSession(
        fetch(
            CLIP + "onnx/text_model_quantized.onnx",
            "73baab855d406190da9faa498cfedf65f15cf309f4cc7385b7b032e6d08e5c3a",
        ),
        providers=["CPUExecutionProvider"],
    )
    vectors = {}
    for label, prompts in LABELS.items():
        vectors[label] = []
        for prompt in prompts:
            ids = np.array([tokenizer.encode(prompt).ids], dtype=np.int64)
            vector = model.run(["text_embeds"], {"input_ids": ids})[0][0]
            vectors[label].append((vector / np.linalg.norm(vector)).tolist())
    output = ROOT / "clip_safety.json"
    tmp = output.with_suffix(".json.tmp")
    tmp.write_text(json.dumps(vectors, allow_nan=False), encoding="utf-8")
    tmp.replace(output)
    print(
        "Verified ViT + CLIP; prepared",
        sum(map(len, vectors.values())),
        "text prototypes",
    )


if __name__ == "__main__":
    main()
