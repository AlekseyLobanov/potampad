import json
from pathlib import Path
import subprocess
import tempfile
import unittest
import os

SCRIPT = Path(__file__).with_name('check-release-environment.sh').resolve()


class ReleaseEnvironment(unittest.TestCase):
    def run_check(self, environment, policy, branches):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            fake = root / 'gh'
            fake.write_text('#!/usr/bin/env python3\nimport os,sys\nprint(os.environ["BRANCHES"] if "deployment-branch-policies" in sys.argv[-1] else os.environ["POLICY"])\n')
            fake.chmod(0o700)
            env = dict(os.environ, PATH=f'{root}:{os.environ["PATH"]}',
                       POLICY=json.dumps({'deployment_branch_policy': policy}),
                       BRANCHES=json.dumps({'total_count': len(branches), 'branch_policies': branches}))
            return subprocess.run(['sh', str(SCRIPT), environment], env=env, capture_output=True).returncode

    def test_explicit_branch_policy_without_second_review(self):
        custom = {'protected_branches': False, 'custom_branch_policies': True}
        master = {'name': 'master', 'type': 'branch'}
        hotfix = {'name': 'release/*', 'type': 'branch'}
        self.assertEqual(self.run_check('public-candidate', custom, [master, hotfix]), 0)
        self.assertEqual(self.run_check('public-release', custom, [master]), 0)
        for branches in ([], [master, hotfix], [{'name': '*'}], [{'name': 'master', 'type': 'tag'}]):
            self.assertNotEqual(self.run_check('public-release', custom, branches), 0)
        self.assertNotEqual(self.run_check('public-release', None, [master]), 0)
