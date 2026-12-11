"""CPU policy for SpireNet's v2.2 native public observation frames."""
import hashlib
import os
from pathlib import Path

import torch

from spire.cycle import CycleBan
from spire.model import ModelConfig, SpireNet, batch_fast_flags_from_encoded, FULL_FAST_FLAGS
from spire.proto import parse_frame
from spire.removal import load_rule
from spire.schema import G, SeatCol, Table
from spire.tokenize import Tokenizer, TokenizerConfig
from spire.vocab import Catalog, Vocab

BASE = Path(__file__).resolve().parent
DESCRIPTION_HASH = "dae3f5c34f045ef580fe2ae7731383d3eae8831fa8363829cca35f47e63373b2"


def _checkpoints():
    files, hashes = {}, {}
    manifest = os.environ.get("ADVISOR_SPIRENET_MANIFEST") or (BASE / "models" / "SHA256SUMS").read_text(encoding="ascii")
    for line in manifest.splitlines():
        digest, filename = line.split()
        role = filename.partition("-")[0]
        if (Path(filename).name != filename or not filename.endswith(".pt")
                or not role.isalpha() or role in files or len(bytes.fromhex(digest)) != 32):
            raise ValueError(f"Invalid SpireNet checkpoint manifest entry: {filename}")
        files[role] = filename
        hashes[role] = digest.lower()
    return files, hashes


# Sampling, inference and packaging all use the same release manifest.
WEIGHTS, _HASHES = _checkpoints()


class SingleDecisionConfig(TokenizerConfig):
    """The CPU worker evaluates one position per call and needs no batch buckets."""
    def bucket(self, n_tokens):
        return n_tokens


class Policy:
    def __init__(self, character, *, optimized=True, checkpoint_path=None):
        if character not in WEIGHTS:
            raise ValueError(f"SpireNet v2.2 has no {character} weights")
        descriptions = BASE / "fair-localization-eng.table"
        if not descriptions.is_file() or hashlib.sha256(descriptions.read_bytes()).hexdigest() != DESCRIPTION_HASH:
            raise ValueError(f"事件描述表缺失或损坏，请使用完整安装包执行「安装或更新」。Missing or damaged event data. Reinstall from the full package. {descriptions}")
        filename = WEIGHTS[character]
        path = Path(checkpoint_path) if checkpoint_path else BASE / "models" / filename
        with path.open("rb") as fh:
            if hashlib.file_digest(fh, "sha256").hexdigest() != _HASHES[character]:
                raise ValueError(f"SpireNet checkpoint checksum mismatch: {filename}")
            fh.seek(0)
            checkpoint = torch.load(fh, map_location="cpu", weights_only=True)
        info = checkpoint["extra"]
        vocab = Vocab.load(BASE / "vocab.json")
        catalog = Catalog.load(BASE / 'catalog.table', vocab)
        self.hashes = (vocab.hash, catalog.hash)
        if self.hashes != (info["vocab_hash"], info["catalog_hash"]):
            raise ValueError("SpireNet catalog/checkpoint mismatch")
        self.character = vocab.id("character", character)
        if info["actor_reset_flags"] != 134216475:
            raise ValueError("Checkpoint requires a different observation encoder")
        settings = info["tokenizer"]
        config = (SingleDecisionConfig(**{**settings, "action_align": 1, "child_align": 1})
                  if optimized else TokenizerConfig(**settings))
        if config.public_history or config.rules_mode != "free":
            raise ValueError("Unsupported SpireNet policy input configuration")
        # Older installations may still contain the v2.1 native extension.
        self.tokenizer = Tokenizer(vocab, config, native=False)
        self.rules = CycleBan(vocab, removal=load_rule(vocab, BASE / "removal-ratings.table"), commit_select=config.commit_select, mode=config.rules_mode,
                              mask_dominated_potion_discard=config.mask_dominated_potion_discard,
                              mask_reward_relic_before_card=config.mask_reward_relic_before_card)
        self.net = SpireNet(self.tokenizer.layout, ModelConfig(**info["model_config"]), catalog)
        self.net.load_state_dict(checkpoint["ema"], strict=True)
        self.net.eval().requires_grad_(False)
        self.optimized = optimized
        if optimized:
            # The worker never mutates weights. Each model switch creates a fresh instance.
            with torch.inference_mode():
                ids = self.net.ids.weight
                self.net._inference_table = torch.cat([ids, self.net.static(ids)])

    def predict(self, payload):
        return self.evaluate(payload)[0]

    @torch.inference_mode()
    def evaluate(self, payload):
        frame = parse_frame(payload)
        if not frame.is_obs or frame.n_actions < 1 or (frame.vocab_hash, frame.catalog_hash) != self.hashes:
            raise ValueError("Unexpected SpireNet observation or vocabulary")
        seat = frame.gvals[G.ACTING_SEAT]
        seats = frame.table(Table.SEATS)
        if not 0 <= seat < len(seats) or seats[seat, SeatCol.CHARACTER_ID] != self.character:
            raise ValueError("SpireNet observation and requested character differ")
        encoded = self.tokenizer.encode_batch((frame,))
        # The player chooses the action. Only rules derivable from the current
        # screen may be applied, never assume that a recommendation was followed.
        self.rules.clear()
        self.rules.observe(frame, encoded.sample(0))
        batch = self.tokenizer.collate_encoded(encoded)
        flags = (batch_fast_flags_from_encoded(encoded, 0, 1, self.tokenizer.layout)
                 if self.optimized else FULL_FAST_FLAGS)
        output = self.net(batch, flags=flags)
        win = output["pwin_logit"][0].float().sigmoid()
        scores = output["logits"][0, :frame.n_actions]
        probs = scores.float().softmax(-1)
        if not probs.isfinite().all():
            raise ValueError("SpireNet returned invalid action probabilities")
        return probs.tolist(), win.item() if win.isfinite() else None
