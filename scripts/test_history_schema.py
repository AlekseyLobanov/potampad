import unittest

from history_schema import ROOT, render


class HistorySchemaTest(unittest.TestCase):
    def test_generated_document_is_current(self):
        self.assertEqual((ROOT / 'api/history.schema.json').read_text(encoding='utf-8'), render())
