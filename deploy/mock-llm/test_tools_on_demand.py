"""The tools-on-demand mode: read_tools, then call_tool, then the answer (ADR-0073)."""
import json
import unittest

from server import TOOLS_ON_DEMAND_SENTINEL, _script_for

PROMPT = '[[mock:tools_on_demand mock_tool_create_item {"title": "t"}]] make one'
OFFERED = ["read_tools", "call_tool", "ask_user"]


def _assistant(name: str, call_id: str, arguments: dict) -> dict:
    return {
        "role": "assistant",
        "tool_calls": [
            {"id": call_id, "type": "function", "function": {"name": name, "arguments": json.dumps(arguments)}}
        ],
    }


def _result(call_id: str, text: str) -> dict:
    return {"role": "tool", "tool_call_id": call_id, "content": text}


class ToolsOnDemandModeTest(unittest.TestCase):
    def _call(self, script):
        self.assertEqual(len(script.tool_calls), 1)
        function = script.tool_calls[0]["function"]
        return function["name"], json.loads(function["arguments"])

    def test_first_the_definition_is_read(self):
        script = _script_for([{"role": "user", "content": PROMPT}], OFFERED)
        self.assertEqual(script.mode, "tools_on_demand")
        self.assertEqual(self._call(script), ("read_tools", {"names": ["mock_tool_create_item"]}))

    def test_then_the_tool_is_run_through_call_tool_with_its_arguments(self):
        messages = [
            {"role": "user", "content": PROMPT},
            _assistant("read_tools", "r1", {"names": ["mock_tool_create_item"]}),
            _result("r1", "{}"),
        ]
        script = _script_for(messages, OFFERED)
        self.assertEqual(
            self._call(script),
            ("call_tool", {"name": "mock_tool_create_item", "arguments": {"title": "t"}}),
        )

    def test_then_the_answer_quotes_the_result_and_ends_with_the_sentinel(self):
        messages = [
            {"role": "user", "content": PROMPT},
            _assistant("read_tools", "r1", {"names": ["mock_tool_create_item"]}),
            _result("r1", "{}"),
            _assistant("call_tool", "c1", {"name": "mock_tool_create_item", "arguments": {"title": "t"}}),
            _result("c1", "CREATED"),
        ]
        script = _script_for(messages, OFFERED)
        self.assertEqual(script.mode, "tools_on_demand_resumed")
        self.assertIsNone(script.tool_calls)
        self.assertIn("CREATED", script.reply)
        self.assertTrue(script.reply.endswith(TOOLS_ON_DEMAND_SENTINEL))

    def test_without_call_tool_offered_the_tool_is_called_by_its_name(self):
        script = _script_for([{"role": "user", "content": PROMPT}], ["ask_user"])
        self.assertEqual(self._call(script), ("mock_tool_create_item", {"title": "t"}))

    def test_a_new_turn_starts_again_from_the_read(self):
        messages = [
            {"role": "user", "content": PROMPT},
            _assistant("call_tool", "c1", {"name": "mock_tool_create_item", "arguments": {}}),
            _result("c1", "CREATED"),
            {"role": "assistant", "content": "done"},
            {"role": "user", "content": PROMPT},
        ]
        self.assertEqual(self._call(_script_for(messages, OFFERED))[0], "read_tools")

    def test_a_malformed_marker_is_the_plain_echo(self):
        script = _script_for([{"role": "user", "content": "[[mock:tools_on_demand tool {oops]]"}], OFFERED)
        self.assertNotEqual(script.mode, "tools_on_demand")

    def test_without_the_marker_nothing_changes(self):
        script = _script_for([{"role": "user", "content": "hello"}], OFFERED)
        self.assertEqual(script.mode, "echo")


if __name__ == "__main__":
    unittest.main()
