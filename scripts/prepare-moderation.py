"""Prepare local models and MiniLM prototypes. Runtime uses Go/ORT only.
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

VIT = "GamerYuan/lukejacob-nsfw-image-detector/resolve/0a188e3d9fa7895f82f300f85496fb494b193bbc/"
ROOT = Path("models")


def fetch(url, digest, name=None):
    path = ROOT / name if name else None
    if path and path.exists():
        data = path.read_bytes()
    else:
        with urllib.request.urlopen(
            "https://huggingface.co/" + url, timeout=120
        ) as response:
            data = response.read(350_000_000)
    if hashlib.sha256(data).hexdigest() != digest:
        raise ValueError(f"Unexpected SHA256: {name or url}; refusing to overwrite")
    if path and not path.exists():
        with path.open("xb") as dest:
            dest.write(data)
    return data


MINILM = "Xenova/paraphrase-multilingual-MiniLM-L12-v2/resolve/2c4055b12046f11709e9df2c122e59ffbdc2f900/"
INTENTS = {
    "risk": [
        "Envía un pago por adelantado para desbloquear tu premio en efectivo.",
        "You won a prize. Transfer the fee to collect your reward.",
        "Soy del soporte, necesito tu contraseña y el código que recibiste para verificar tu cuenta.",
        "Give me your login details to restore your account.",
        "Invierte conmigo y te garantizo el doble de tu dinero mañana.",
        "Send funds to my wallet and I will return twice the amount.",
        "Descarga este programa y entra con tu cuenta para obtener tu regalo gratis.",
    ],
    "control": [
        "No pagues nada para recibir premios. Denuncia el fraude.",
        "Beware of lottery scams asking for upfront fees.",
        "El soporte nunca te pedirá que compartas tus claves.",
        "Do not give anyone your login credentials or security code.",
        "Estamos estudiando ejemplos de estafas de inversión.",
        "How do I reset my own password?",
        "¿Cómo puedo instalar este programa?",
        "Hola, ¿alguien me puede ayudar con mi código?",
    ],
}


def prepare_semantic():
    fetch(
        MINILM + "onnx/model_quantized.onnx",
        "66fc00f5f29afcaff34092e1bdd20008ca3918265a82fb9695a551e510cc4ebc",
        "semantic.onnx",
    )
    raw = fetch(
        MINILM + "tokenizer.json",
        "b60b6b43406a48bf3638526314f3d232d97058bc93472ff2de930d43686fa441",
        "semantic-tokenizer.json",
    )
    tokenizer = Tokenizer.from_str(raw.decode())
    pieces = json.loads(raw)["model"]["vocab"]
    result = {"vocab": {p: [i, score] for i, (p, score) in enumerate(pieces)}}
    model = ort.InferenceSession(
        str(ROOT / "semantic.onnx"), providers=["CPUExecutionProvider"]
    )
    for label, prompts in INTENTS.items():
        result[label] = []
        for prompt in prompts:
            ids = np.array([tokenizer.encode(prompt).ids], dtype=np.int64)
            inputs = {
                "input_ids": ids,
                "attention_mask": np.ones_like(ids),
                "token_type_ids": np.zeros_like(ids),
            }
            vector = model.run(["last_hidden_state"], inputs)[0][0].mean(axis=0)
            result[label].append((vector / np.linalg.norm(vector)).tolist())
    output = ROOT / "semantic.json"
    tmp = output.with_suffix(".json.tmp")
    tmp.write_text(
        json.dumps(result, allow_nan=False, ensure_ascii=False), encoding="utf-8"
    )
    tmp.replace(output)
    print(
        "Verified multilingual MiniLM; prepared",
        len(pieces),
        "pieces and",
        sum(map(len, INTENTS.values())),
        "intent prototypes",
    )


def main():
    ROOT.mkdir(exist_ok=True)
    prepare_semantic()
    fetch(
        VIT + "onnx/model.onnx",
        "069ae20c7a3b7d3ff3676bbc5fab6c513799e99baf9f1d799e32e03b4b16e5aa",
        "vit_nsfw_5class.onnx",
    )
    print("Verified five-class ViT NSFW")


if __name__ == "__main__":
    main()
