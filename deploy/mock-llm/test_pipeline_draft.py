"""The Build with AI pipeline draft mode: a fixed, valid answer chosen by a marker in the prompt."""
import json
import unittest

from server import PIPELINE_DRAFT_REPLY, _script_for


class PipelineDraftModeTest(unittest.TestCase):
    def test_the_marker_answers_with_the_fixed_pipeline_and_names_the_mode(self):
        script = _script_for([{"role": "user", "content": "[[mock:pipeline_draft]] a pipeline that runs a script"}])
        self.assertEqual(script.mode, "pipeline_draft")
        self.assertEqual(script.reply, PIPELINE_DRAFT_REPLY)
        self.assertIsNone(script.tool_calls)

    def test_the_answer_is_one_json_document_with_one_code_node(self):
        definition = json.loads(PIPELINE_DRAFT_REPLY)
        self.assertEqual(definition["entry_point"], definition["nodes"][0]["id"])
        self.assertEqual([node["type"] for node in definition["nodes"]], ["code"])

    def test_without_the_marker_the_answer_is_still_the_echo(self):
        script = _script_for([{"role": "user", "content": "describe a pipeline"}])
        self.assertNotEqual(script.mode, "pipeline_draft")
        self.assertIn("describe a pipeline", script.reply)


if __name__ == "__main__":
    unittest.main()
