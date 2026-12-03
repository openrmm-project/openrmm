#!/usr/bin/env python3
"""Tests for check-workflow-policy.py rules 6 and 7, run by CI next to it."""
import importlib.util
import pathlib
import tempfile
import textwrap
import unittest

HERE = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('policy', HERE / 'check-workflow-policy.py')
policy = importlib.util.module_from_spec(spec)
spec.loader.exec_module(policy)

SHA = '0123456789abcdef0123456789abcdef01234567'

HEADER = """\
on:
  push:
    tags: ['v*']
permissions: {}
jobs:
"""

KEY_STEP = f"""\
      - name: Sign
        env:
          RMM_SIGNING_KEY: ${{{{ secrets.RMM_SIGNING_KEY }}}}
        run: ./rmm-sign release/*
"""


def job(name, steps, permissions='contents: read'):
    return f"""\
  {name}:
    runs-on: ubuntu-latest
    permissions:
      {permissions}
    steps:
{steps}"""


def download(**inputs):
    lines = ''.join(f'          {key}: {value}\n' for key, value in inputs.items())
    return f'      - uses: actions/download-artifact@{SHA}\n        with:\n{lines}'


def problems(*jobs):
    with tempfile.TemporaryDirectory() as root:
        path = pathlib.Path(root) / 'release.yml'
        path.write_text(HEADER + ''.join(jobs))
        return policy.check(path)


class KeyJobActions(unittest.TestCase):
    def test_third_party_action_beside_the_keys(self):
        found = problems(job('publish', f'      - uses: anchore/sbom-action/download-syft@{SHA}\n' + KEY_STEP))
        self.assertEqual(len(found), 1)
        self.assertIn('publish holds signing key material and runs anchore/sbom-action/download-syft', found[0])

    def test_github_actions_and_the_release_uploader_beside_the_keys(self):
        steps = (f'      - uses: actions/checkout@{SHA}\n'
                 + KEY_STEP
                 + f'      - uses: softprops/action-gh-release@{SHA}\n')
        self.assertEqual(problems(job('publish', steps)), [])

    def test_third_party_action_in_a_job_without_keys(self):
        steps = (f'      - uses: anchore/sbom-action/download-syft@{SHA}\n'
                 "      - if: ${{ secrets.RMM_SIGNING_KEY != '' }}\n"
                 '        run: syft dir:release\n')
        self.assertEqual(problems(job('sbom', steps)), [])


class ArtifactsByID(unittest.TestCase):
    def test_by_name_or_pattern_beside_the_keys(self):
        for inputs in ({'name': 'portable-binaries'}, {'pattern': "'*-binaries'"},
                       {'artifact-ids': '1', 'name': 'portable-binaries'}):
            with self.subTest(inputs=inputs):
                found = problems(job('publish', download(path='release', **inputs) + KEY_STEP))
                self.assertEqual(len(found), 1)
                self.assertIn('publish takes an artifact by name or pattern', found[0])

    def test_by_name_where_an_oidc_token_is(self):
        found = problems(job('image', download(name='signed-release'), 'id-token: write'))
        self.assertEqual(len(found), 1)
        self.assertIn('image takes an artifact by name or pattern', found[0])

    def test_by_id(self):
        steps = download(**{'artifact-ids': '${{ needs.portable.outputs.artifact-id }}', 'path': 'release'})
        self.assertEqual(problems(job('publish', steps + KEY_STEP)), [])
        self.assertEqual(problems(job('image', steps, 'id-token: write')), [])

    def test_by_name_without_keys_or_oidc(self):
        self.assertEqual(problems(job('report', download(name='coverage'))), [])


class RepositoryWorkflows(unittest.TestCase):
    def test_every_rule_holds(self):
        workflows = HERE.parent / 'workflows'
        found = [problem for path in sorted(workflows.glob('*.yml')) for problem in policy.check(path)]
        self.assertEqual(found, [])


if __name__ == '__main__':
    unittest.main()
