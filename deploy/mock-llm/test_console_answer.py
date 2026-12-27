"""The console answer mode: a fixed answer with outside images and links, chosen by a marker in the prompt."""
import unittest

from server import CONSOLE_ANSWER_REPLY, _script_for


class ConsoleAnswerModeTest(unittest.TestCase):
    def test_the_marker_answers_with_the_fixed_text_and_names_the_mode(self):
        script = _script_for([{"role": "user", "content": "Show me [[mock:console_answer]]"}])
        self.assertEqual(script.mode, "console_answer")
        self.assertEqual(script.reply, CONSOLE_ANSWER_REPLY)
        self.assertIsNone(script.tool_calls)

    def test_the_text_holds_an_outside_image_an_outside_link_an_html_image_and_a_console_link(self):
        self.assertIn("![chart](https://assistant-outside.invalid/", CONSOLE_ANSWER_REPLY)
        self.assertIn("[open the report](https://assistant-outside.invalid/", CONSOLE_ANSWER_REPLY)
        self.assertIn('<img src="https://assistant-outside.invalid/', CONSOLE_ANSWER_REPLY)
        self.assertIn("[Budgets](/console/budgets)", CONSOLE_ANSWER_REPLY)

    def test_without_the_marker_the_answer_is_still_the_echo(self):
        script = _script_for([{"role": "user", "content": "show me the chart"}])
        self.assertNotEqual(script.mode, "console_answer")


if __name__ == "__main__":
    unittest.main()
