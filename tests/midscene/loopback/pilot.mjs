import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { once } from 'node:events';
import { readFileSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';
const cases = [
  ['fixtures/screenshots/CCP-GPU-desktop-1440.png', 'desktop', true],
  ['fixtures/screenshots/CCP-GPU-mobile-390.png', 'mobile', true],
  ['fixtures/controls/desktop-wrong.png', 'desktop', false],
  ['fixtures/controls/mobile-wrong.png', 'mobile', false],
  ["fixtures/controls/mobile-missing.png", "mobile", false],
  ['fixtures/controls/mobile-ambiguous.png', 'mobile', false],
];
const sha = bytes => createHash('sha256').update(bytes).digest('hex');
let current;
const calls = [];
const suite = { accepted: 0, rejected: 0 };
const server = createServer(async (req, res) => {
  try {
    assert.equal(req.method, 'POST');
    assert.equal(req.url, '/v1/chat/completions');
    assert.equal(req.headers.authorization, 'Bearer fixture-only');
    const chunks = [];
    let size = 0;
    for await (const chunk of req) {
      size += chunk.length;
      assert.ok(size < 2_000_000);
      chunks.push(chunk);
    }
    const body = JSON.parse(Buffer.concat(chunks));
    const parts = body.messages.flatMap(m => Array.isArray(m.content) ? m.content : []);
    const urls = parts.filter(p => p.type === 'image_url').map(p => p.image_url.url);
    assert.equal(urls.length, 1);
    const match = /^data:image\/(?:png|jpeg|webp);base64,([A-Za-z0-9+/=]+)$/.exec(urls[0]);
    assert.ok(match, 'expected a real screenshot payload');
    const bytes = Buffer.from(match[1], 'base64');
    assert.ok(bytes.length > 2000);
    const ocr = spawnSync('tesseract', ['stdin','stdout','-l','eng','--psm','6'],
      {input:bytes,encoding:'utf8',timeout:10000,maxBuffer:100_000});
    assert.equal(ocr.status, 0, 'OCR failed');
    const rows = ocr.stdout.split(/\r?\n/).map(x => x.trim());
    const rx = current.layout === 'desktop'
      ? /^nvidia\.com\/gpu\s+1\s+4\s+(\d+)(?:\s+.*)?$/i
      : /^Allocatable\s+(\d+)$/i;
    const candidates = rows.map(r => rx.exec(r)).filter(Boolean).map(r => Number(r[1]));
    if (current.layout === 'mobile') {
      assert.equal(rows.filter(x => /^nvidia\.com\/gpu$/i.test(x)).length, 1);
      assert.equal(rows.filter(x => /\bbrowser-live-node\b/.test(x)).length, 1);
    }
    const pass = candidates.length === 1 && candidates[0] === 3;
    const observed = `OCR candidates: [${candidates.join(', ')}]`;
    calls.push({case:current.path, wireSha256:sha(bytes), wireBytes:bytes.length,candidates,pass});
    const content = `<observation>${observed}</observation><data-json>{"StatementIsTruthy":${pass}}</data-json>`;
    res.setHeader('Content-Type','application/json');
    res.end(JSON.stringify({id:'chatcmpl-fixture',object:'chat.completion',created:1,model:'gpt-4o',choices:[
      {index:0,message:{role:'assistant',content},finish_reason:'stop'}],usage:{prompt_tokens:1,completion_tokens:1,total_tokens:2}}));
  } catch (error) {
    console.error('Loopback provider:', error.message);
    res.writeHead(400,{'Content-Type':'application/json'});
    res.end(JSON.stringify({error:{message:error.message}}));
  }
});
server.listen(0,'127.0.0.1');
await once(server,'listening');
Object.assign(process.env,{
  MIDSCENE_MODEL_NAME:'gpt-4o',
  MIDSCENE_MODEL_API_KEY:'fixture-only',
  MIDSCENE_MODEL_BASE_URL:`http://127.0.0.1:${server.address().port}/v1`,
  MIDSCENE_MODEL_RETRY_COUNT:'0',
  MIDSCENE_MODEL_TIMEOUT:'15000',
  MIDSCENE_REPORT_QUIET:'1',
  MIDSCENE_RUN_DIR:'midscene-output',
});
const {Agent} = await import('@midscene/core/agent');
try {
  for(const [path,layout,expected] of cases) {
    current={path,layout};
    const bytes=readFileSync(path);
    const device = {
      interfaceType:'static',
      screenshotBase64: async () => 'data:image/png;base64,' + bytes.toString('base64'),
      size: async () => ({width:bytes.readUInt32BE(16),height:bytes.readUInt32BE(20)}),
      actionSpace: () => [],
      destroy: async () => {},
    };
    const agent=new Agent(device,{generateReport:false,reportFileName:path.split('/').at(-1).replace('.png',''),cache:false});
    const count=calls.length;
    const prompt='Does the NVIDIA GPU row in the screenshot display Allocatable exactly 3, with no ambiguity?';
    try {
      const opts={domIncluded:false,screenshotIncluded:true,keepRawResponse:true};
      const result=await agent.aiAssert(prompt,undefined,opts);
      assert.equal(calls.length,count+1,'expected exactly one local provider call');
      assert.equal(result.pass,expected,result.message);
      assert.match(result.thought??'',/OCR candidates:/,'must be a parsed provider verdict');
      suite[result.pass ? "accepted" : "rejected"]++;
      console.log(JSON.stringify({...calls.at(-1),sourceSha256:sha(bytes),sdkPass:result.pass,expected}));
    } finally { await agent.destroy(); }
  }
  assert.deepEqual(suite,{accepted:2,rejected:4});
} finally { server.closeAllConnections();await new Promise(resolve=>server.close(resolve)); }
