"""Trains Shardline's inference model and writes it for the Go kernel.

The model is a small fully connected network (64 → 1024 → 512 → 10, ReLU)
that recognises handwritten digits from scikit-learn's bundled 8×8 digits
dataset (no download needed). The held-out test images become the inference
workload: every job classifies some of them.

    python3 tools/train_digits.py      # writes internal/kernel/model/*.bin

Output files (little-endian):
  digits.bin       "SHDM", version u32, layer count u32, then per layer:
                   in u32, out u32, weights out×in f32 (row per output), bias out f32
  digits_test.bin  "SHDD", version u32, count u32, dim u32,
                   pixels count×dim u8 (0–16), labels count u8
"""
import struct
from pathlib import Path

import numpy as np
from sklearn.datasets import load_digits
from sklearn.model_selection import train_test_split
from sklearn.neural_network import MLPClassifier

OUT = Path(__file__).resolve().parent.parent / "internal" / "kernel" / "model"
SEED = 7

X, y = load_digits(return_X_y=True)
X_train, X_test, y_train, y_test = train_test_split(X, y, test_size=0.25, random_state=SEED, stratify=y)
model = MLPClassifier(hidden_layer_sizes=(1024, 512), activation="relu", max_iter=300, random_state=SEED)
model.fit(X_train / 16.0, y_train)
print(f"test accuracy: {model.score(X_test / 16.0, y_test):.4f} on {len(y_test)} held-out images")

OUT.mkdir(parents=True, exist_ok=True)
with open(OUT / "digits.bin", "wb") as f:
    f.write(b"SHDM" + struct.pack("<II", 1, len(model.coefs_)))
    for w, b in zip(model.coefs_, model.intercepts_):
        n_in, n_out = w.shape
        f.write(struct.pack("<II", n_in, n_out))
        f.write(np.ascontiguousarray(w.T, dtype="<f4").tobytes())  # one row per output neuron
        f.write(np.asarray(b, dtype="<f4").tobytes())
with open(OUT / "digits_test.bin", "wb") as f:
    f.write(b"SHDD" + struct.pack("<III", 1, len(y_test), X_test.shape[1]))
    f.write(np.asarray(X_test, dtype="u1").tobytes())
    f.write(np.asarray(y_test, dtype="u1").tobytes())
print("wrote", OUT / "digits.bin", "and", OUT / "digits_test.bin")
