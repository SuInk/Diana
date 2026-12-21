import assert from 'node:assert/strict';
import test from 'node:test';
import {
  entriesFromSecretJSON,
  mcpTransportBadgeLabel,
  parseMCPImportJSON,
  secretJSONFromEntries,
  splitMCPCommandTokens,
} from './mcp-config.ts';

test('parseMCPImportJSON parses standard Claude/Cursor mcpServers wrapper and fenced code blocks', () => {
  const parsed = parseMCPImportJSON(`\`\`\`json
  {
    "mcpServers": {
      "memory": {
        "command": "npx -y @modelcontextprotocol/server-memory",
        "env": {
          "MEMORY_FILE_PATH": "/tmp/memory.json"
        }
      },
      "local-sse": {
        "type": "sse",
        "url": "http://127.0.0.1:8080/sse",
        "headers": {
          "Authorization": "Bearer demo"
        },
        "disabled": true
      }
    }
  }
  \`\`\``);
  assert.equal(parsed.length, 2);
  assert.equal(parsed[0].name, 'memory');
  assert.equal(parsed[0].mode, 'stdio');
  assert.equal(parsed[0].command, 'npx');
  assert.deepEqual(parsed[0].args, ['-y', '@modelcontextprotocol/server-memory']);
  assert.deepEqual(parsed[0].env, { MEMORY_FILE_PATH: '/tmp/memory.json' });
  assert.equal(parsed[0].enabled, true);

  assert.equal(parsed[1].name, 'local-sse');
  assert.equal(parsed[1].mode, 'http');
  assert.equal(parsed[1].httpMode, 'sse');
  assert.equal(parsed[1].url, 'http://127.0.0.1:8080/sse');
  assert.equal(parsed[1].enabled, false);
});

test('parseMCPImportJSON parses partial key-value snippet and bare server object', () => {
  const snippet = parseMCPImportJSON(`"fetch": { "command": "uvx", "args": ["mcp-server-fetch"], "working_directory": "~/work" },`);
  assert.equal(snippet.length, 1);
  assert.equal(snippet[0].name, 'fetch');
  assert.equal(snippet[0].command, 'uvx');
  assert.deepEqual(snippet[0].args, ['mcp-server-fetch']);
  assert.equal(snippet[0].cwd, '~/work');

  const bare = parseMCPImportJSON(`{"url": "http://localhost:3000/mcp", "transport": "streamable-http"}`);
  assert.equal(bare.length, 1);
  assert.equal(bare[0].name, '');
  assert.equal(bare[0].mode, 'http');
  assert.equal(bare[0].httpMode, 'streamable_http');
});

test('splitMCPCommandTokens splits bare launcher commands but keeps paths with spaces intact', () => {
  assert.deepEqual(splitMCPCommandTokens('npx -y "@scope/pkg" --root "/tmp/a b"'), {
    command: 'npx',
    args: ['-y', '@scope/pkg', '--root', '/tmp/a b'],
  });
  assert.equal(splitMCPCommandTokens('C:\\Program Files\\MCP\\server.exe --stdio'), null);
  assert.equal(splitMCPCommandTokens('/opt/My Tools/bin/mcp-server'), null);
});

test('key-value row helpers preserve empty secret placeholders and labels', () => {
  const rows = entriesFromSecretJSON('{"GITEA_HOST":"https://git.example.com","GITEA_ACCESS_TOKEN":""}');
  assert.equal(rows.length, 2);
  rows.push({ key: ' EXTRA ', value: '1' });
  const json = secretJSONFromEntries(rows);
  assert.deepEqual(JSON.parse(json), {
    GITEA_HOST: 'https://git.example.com',
    GITEA_ACCESS_TOKEN: '',
    EXTRA: '1',
  });
  assert.equal(mcpTransportBadgeLabel('stdio'), '本地进程');
  assert.equal(mcpTransportBadgeLabel('sse'), 'SSE');
  assert.equal(mcpTransportBadgeLabel('streamable_http'), 'HTTP');
});
