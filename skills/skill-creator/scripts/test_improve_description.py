"""Run from the skill root: python3 -m unittest scripts.test_improve_description"""

import sys
import types
import unittest

# The request shape is what is under test; no SDK or network is needed.
sys.modules.setdefault("anthropic", types.SimpleNamespace(Anthropic=object))

from scripts.improve_description import improve_description

ENABLED = {"type": "enabled", "budget_tokens": 10000}
ADAPTIVE = {"type": "adaptive", "display": "summarized"}


class FakeClient:
    """Returns an over-long first answer so the shorten request is sent too."""

    def __init__(self):
        self.messages = self
        self.thinking = []

    def create(self, **kwargs):
        self.thinking.append(kwargs["thinking"])
        length = 2000 if len(self.thinking) == 1 else 10
        block = types.SimpleNamespace(type="text", text="x" * length)
        return types.SimpleNamespace(content=[block])


def thinking_sent(model):
    client = FakeClient()
    results = {"results": [], "summary": {"passed": 0, "total": 0}}
    improve_description(client, "demo", "body", "old", results, [], model)
    return client.thinking


class ThinkingConfigTest(unittest.TestCase):
    def test_adaptive_models(self):
        for model in (
            "claude-sonnet-5-5",
            "claude-opus-4-7",
            "claude-opus-5",
            "claude-haiku-5-5",
            "claude-fable-5",
        ):
            with self.subTest(model=model):
                self.assertEqual(thinking_sent(model), [ADAPTIVE, ADAPTIVE])

    def test_budget_models(self):
        for model in (
            "claude-sonnet-4-5",
            "claude-sonnet-4-20250514",
            "claude-opus-4-6",
            "claude-haiku-4-5-20251001",
            "claude-3-7-sonnet-latest",
        ):
            with self.subTest(model=model):
                self.assertEqual(thinking_sent(model), [ENABLED, ENABLED])


if __name__ == "__main__":
    unittest.main()
