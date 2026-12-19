"""Run installer regression checks without downloads or touching a real installation."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).with_name("install.sh").read_text()


def section(start, end):
    return SCRIPT[SCRIPT.index(start):SCRIPT.index(end, SCRIPT.index(start))]


class InstallerTests(unittest.TestCase):
    def run_shell(self, script, root, **env):
        return subprocess.run(
            ["sh", "-eu", "-c", script],
            env={**os.environ, "HOME": str(root), **env},
            text=True, capture_output=True,
        )

    def test_options_replace_environment_configuration(self):
        parser = section('repo=', '# 管道安装')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            result = self.run_shell(
                'set -- --dir "$HOME/custom space" --host 0.0.0.0 --port 18081 --no-start --yes\n' +
                parser + '\nprintf "%s\n" "$install_dir" "$host" "$port" "$start_after_install" "$interactive"',
                root, DIANA_PORT='9999', DIANA_HOST='bad-host', DIANA_INSTALL_DIR='/wrong')
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.splitlines(),
                             [str(root / 'custom space'), '0.0.0.0', '18081', 'false', 'false'])
            result = self.run_shell(parser + '\nprintf "%s\n" "$host" "$port"',
                                    root, DIANA_PORT='9999', DIANA_HOST='bad-host')
            self.assertEqual(result.stdout.splitlines(), ['127.0.0.1', '18080'])

    def test_invalid_options_fail_before_installation(self):
        for args in [['--port'], ['--unknown']]:
            result = subprocess.run(['sh', str(Path(__file__).with_name('install.sh')), *args],
                                    capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('option' if args[0] == '--unknown' else 'Missing value', result.stderr)

    def test_scope(self):
        selection = section('# 默认安装给当前用户', '\nfail() {')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            selection = selection.replace('/opt/diana', str(root / 'system'))
            for scope, uid, target, expected, succeeds in [
                ('auto', '501', '', 'user', True),
                ('user', '501', '', 'user', True),
                ('auto', '501', str(root / 'custom space'), 'user', True),
                ('system', '501', '', 'system', True),
                ('system', '0', '', 'system', True),
                ('auto', '0', '', 'system', True),
            ]:
                with self.subTest(scope=scope, uid=uid, target=target):
                    result = self.run_shell(
                        'need_elevation=false\nid() { echo "$TEST_UID"; };\n' + selection +
                        '\nprintf "%s\\n%s" "$install_scope" "$install_dir"',
                        root, install_scope=scope, install_dir=target, TEST_UID=uid)
                    self.assertEqual(result.returncode == 0, succeeds, result.stderr)
                    if succeeds:
                        lines = result.stdout.splitlines()
                        self.assertEqual(lines[0], expected)
                        self.assertEqual(lines[1], target or str(
                            root / ('system' if expected == 'system' else '.local/share/diana')))
            (root / 'system').mkdir()
            (root / 'system/.installed-version').touch()
            # 已有系统安装且没指定目录：沿用它并标记需要提权，而不是另装一套。
            result = self.run_shell(
                'id() { echo 501; };\n' + selection +
                '\nprintf "%s\\n%s\\n%s" "$install_scope" "$install_dir" "$need_elevation"',
                root, install_scope='auto', install_dir='')
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.splitlines(), ['system', str(root / 'system'), 'true'])
            # 显式 --scope user 与已有系统安装冲突，仍然拦住。
            result = self.run_shell(
                'id() { echo 501; };\n' + selection,
                root, install_scope='user', install_dir='')
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('Existing Diana installation', result.stderr)

    def test_existing_system_scope_is_preserved(self):
        selection = section('# 默认安装给当前用户', '\nfail() {')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / '.install-scope').write_text('system\n')
            for uid in ['501', '0']:
                result = self.run_shell(
                    'id() { echo "$TEST_UID"; };\n' + selection +
                    '\nprintf "%s" "$install_scope"',
                    root, install_scope='auto', install_dir=str(root), TEST_UID=uid)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, 'system')

    def test_persistent_path_is_idempotent(self):
        setup = section('ensure_command_dir_on_path() {', '\n# `diana` 命令入口')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for shell, rc in [('zsh', '.zshrc'), ('bash', '.bashrc'),
                              ('sh', '.profile'), ('fish', '.config/fish/conf.d/diana.fish')]:
                result = self.run_shell(
                    setup + '\ncommand_dir="$HOME/.local/bin"\n'
                    'ensure_command_dir_on_path\nensure_command_dir_on_path',
                    root, SHELL='/bin/' + shell, ZDOTDIR=str(root))
                self.assertEqual(result.returncode, 0, result.stderr)
                text = (root / rc).read_text()
                self.assertEqual(text.count('$HOME/.local/bin'), 1)


    def test_package_selection_prefers_program_and_falls_back_to_archive(self):
        # 清单里有程序本身就下它；旧版本只有 tar.gz 时退回完整包，安装名照清单取。
        selection = section('manifest_value() {', 'case "$expected" in')
        program = '{"asset":"diana-linux-amd64","sha256":"%s","format":"exe","install_as":"diana"}' % ('b' * 64)
        archive = '{"asset":"diana-linux-amd64.tar.gz","sha256":"%s","format":"tar.gz","install_as":"diana-webui"}' % ('a' * 64)
        app = ('{"asset":"diana-macos-amd64.zip","sha256":"%s","format":"app.zip",'
               '"binary":"Diana.app/Contents/MacOS/diana","install_as":"diana"}' % ('c' * 64))
        cases = [
            ('linux', [archive, program], 'program diana-linux-amd64 ' + 'b' * 64 + ' diana'),
            ('linux', [archive], 'tar.gz diana-linux-amd64.tar.gz ' + 'a' * 64 + ' diana-webui'),
            ('macos', [archive.replace('linux', 'macos'), program.replace('linux', 'macos')],
             'program diana-macos-amd64 ' + 'b' * 64 + ' diana'),
            # macOS 清单里有签好名的 Diana.app 就装它；Linux 不认这条。
            ('macos', [archive.replace('linux', 'macos'), program.replace('linux', 'macos'), app],
             'app diana-macos-amd64.zip ' + 'c' * 64 + ' diana'),
            ('linux', [archive, program, app.replace('macos', 'linux')],
             'program diana-linux-amd64 ' + 'b' * 64 + ' diana'),
        ]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for package_os, packages, want in cases:
                manifest = root / 'latest.json'
                manifest.write_text('{"releases":[{"packages":[' + ',\n '.join(packages) + ']}]}')
                result = self.run_shell(
                    'need_command() { :; }\nbinary_name=diana\n' + selection +
                    'printf "%s %s %s %s" "$package_format" "$archive_name" "$expected" "$binary_name"',
                    root, manifest_path=str(manifest), package_os=package_os,
                    package_name='diana-%s-amd64' % package_os, temp_dir=str(root))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, want)


if __name__ == '__main__':
    unittest.main()
