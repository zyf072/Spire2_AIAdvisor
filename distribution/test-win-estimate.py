"""Check both HUD numbers against one actual SpireNet forward per bundled frame."""
import json
import os
import sys
import tempfile
from pathlib import Path
from unittest.mock import patch

import torch

ROOT = (Path(sys.argv[1]) if len(sys.argv) > 1 else Path(__file__).resolve().parents[1]) / "spirenet"
sys.path.insert(0, str(ROOT))
import policy
from policy import Policy, WEIGHTS
from spire.tactical_mech import load_localization_tables

# Never silently fall back to a developer's external game data. Test the same
# resolution used by the worker, including a conflicting environment override.
with tempfile.TemporaryDirectory() as tmp:
    other = Path(tmp) / "fair-localization-eng.table"
    bundled = json.loads((ROOT / other.name).read_text(encoding="utf-8"))["tables"]
    assert bundled["events"] and bundled["ancients"]
    with patch.object(policy, "BASE", Path(tmp)):
        for damaged in (False, True):
            if damaged:
                other.write_text('{"tables": {}}', encoding="utf-8")
            try:
                Policy("IRONCLAD")
            except ValueError as exc:
                assert "Missing or damaged event data" in str(exc), exc
            else:
                raise AssertionError("Missing or invalid event data accepted")
    with patch.dict(os.environ, SPIREHOST_LOCALIZATION=str(other)):
        assert load_localization_tables() == bundled

torch.set_num_threads(3)
for role in WEIGHTS:
    model = Policy(role)
    reference = Policy(role, optimized=False)
    frames = sorted((ROOT / "probes" / ("" if role == "IRONCLAD" else role)).glob("*.frame"))
    assert frames, role
    outputs = []
    hook = model.net.register_forward_hook(lambda module, args, out: outputs.append(out))
    for frame in frames:
        outputs.clear()
        scores, win = model.evaluate(frame.read_bytes())
        assert len(outputs) == 1
        expected = outputs[0]["pwin_logit"][0].float().sigmoid().item()
        assert win == expected and 0 <= win <= 1
        assert scores == outputs[0]["logits"][0, :len(scores)].float().softmax(-1).tolist()
        baseline, old_win = reference.evaluate(frame.read_bytes())
        assert len(scores) == len(baseline) and max(abs(a-b) for a,b in zip(scores, baseline)) < 5e-5
        assert abs(win-old_win) < 5e-5 and scores.index(max(scores)) == baseline.index(max(baseline))
        print(role, frame.stem, f"win={win:.4f} best={max(scores):.4f}")
    hook.remove()
