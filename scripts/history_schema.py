"""Generate the portable JSON Schema from OpenAPI's history components."""

import argparse
import json
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
PREFIX = '#/components/schemas/'


def history_schema(document):
    """Project the referenced OpenAPI 3.0 schemas to JSON Schema draft-07."""
    definitions = {}
    components = document['components']['schemas']

    def convert(node):
        if isinstance(node, list):
            return [convert(child) for child in node]
        if not isinstance(node, dict):
            return node
        if '$ref' in node:
            name = node['$ref'].removeprefix(PREFIX)
            if name not in definitions:
                definitions[name] = convert(components[name])
            return {'$ref': '#/definitions/' + name}
        result = {key: convert(value) for key, value in node.items() if key != 'nullable'}
        if node.get('nullable'):
            result['type'] = [result['type'], 'null']
        return result

    roots = [convert({'$ref': PREFIX + name}) for name in ('HistoryExportV1', 'HistoryExport')]
    return {
        '$schema': 'http://json-schema.org/draft-07/schema#',
        'title': 'PotamPad portable history',
        'oneOf': roots,
        'definitions': definitions,
    }


def render():
    document = json.loads((ROOT / 'api/openapi.json').read_text(encoding='utf-8'))
    return json.dumps(history_schema(document), indent=2, ensure_ascii=False) + '\n'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--check', action='store_true')
    args = parser.parse_args()
    destination = ROOT / 'api/history.schema.json'
    expected = render()
    if args.check:
        if destination.read_text(encoding='utf-8') != expected:
            parser.error('history.schema.json needs regeneration')
    else:
        destination.write_text(expected, encoding='utf-8')


if __name__ == '__main__':
    main()
