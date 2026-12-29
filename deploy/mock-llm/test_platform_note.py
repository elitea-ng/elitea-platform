"""The platform's note of the date (issue 4932): the mock answers the message, not the note.

Run from this directory: `python3 -m unittest test_platform_note`.
"""
import unittest

from server import _last_user_text, _message_text, _platform_notes, _reply_for

NOTE = "[Platform note, not part of the message: sent on Monday, 2026-12-28 (UTC).]"


class PlatformNoteTest(unittest.TestCase):
    def test_a_note_in_its_own_part_is_not_part_of_the_message(self):
        message = {"role": "user", "content": [{"type": "text", "text": "hello"}, {"type": "text", "text": NOTE}]}
        self.assertEqual(_message_text(message), "hello")
        self.assertEqual(_last_user_text([message]), "hello")
        self.assertEqual(_platform_notes([message]), [NOTE])

    def test_a_note_at_the_end_of_a_joined_string_is_not_part_of_the_message(self):
        message = {"role": "user", "content": f"hello\n\n{NOTE}"}
        self.assertEqual(_message_text(message), "hello")
        self.assertEqual(_platform_notes([message]), [NOTE])

    def test_the_echo_does_not_carry_the_note(self):
        messages = [{"role": "user", "content": [{"type": "text", "text": "ping"}, {"type": "text", "text": NOTE}]}]
        self.assertNotIn("Platform note", _reply_for(messages))
        self.assertTrue(_reply_for(messages).endswith("ping"))

    def test_a_message_without_a_note_is_unchanged(self):
        message = {"role": "user", "content": [{"type": "text", "text": "a [Platform note] in words"}]}
        self.assertEqual(_message_text(message), "a [Platform note] in words")
        self.assertEqual(_platform_notes([message]), [])

    def test_a_note_in_the_middle_of_a_message_is_the_persons_text(self):
        text = f"I typed {NOTE} myself, then went on"
        message = {"role": "user", "content": text}
        self.assertEqual(_message_text(message), text)


if __name__ == "__main__":
    unittest.main()
