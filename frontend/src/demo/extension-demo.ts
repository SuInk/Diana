import type { ManagedExtension } from '../api';

const entries: Array<ManagedExtension & {content?:string;files?:Record<string,string>;config?:Record<string,any>;preset?:string;preset_transport?:string;preset_values?:Record<string,string>}> = [
  {kind:'skill',id:'skill:bot-protocol',name:'bot-protocol',description:'平台群操作与 Diana 回复设置',source:'builtin:bot-protocol',managed:false,enabled:true,content:'---\nname: bot-protocol\ndescription: 平台协议与回复配置\n---\n使用平台协议工具查询群信息，使用 bot_config 修改回复设置。'},
  {kind:'skill',id:'skill:daily-summary',name:'daily-summary',description:'整理讨论中的待办与结论',source:'managed',managed:true,enabled:true,keywords:['总结','待办'],content:'---\nname: daily-summary\ndescription: 整理讨论中的待办与结论\n---\n根据提供的讨论内容整理待办。'},
  {kind:'skill',id:'skill:release-notes',name:'release-notes',description:'按仓库发布记录整理更新说明',source:'managed',managed:true,enabled:true,bundled:true,content:'---\nname: release-notes\ndescription: 按仓库发布记录整理更新说明\n---\n先用 `run_skill_script` 执行 `scripts/collect_notes.py` 汇总提交分组，再结合 `references/template.md` 整理发布说明。',files:{'scripts/collect_notes.py':'#!/usr/bin/env python3\nimport json\nimport sys\n\n\ndef main() -> None:\n    tag = sys.argv[1] if len(sys.argv) > 1 else "v0.1.0"\n    print(json.dumps({"tag": tag, "sections": ["新增功能", "优化改进", "Bug 修复"]}, ensure_ascii=False))\n\n\nif __name__ == "__main__":\n    main()\n','references/template.md':'# 发布说明模板\n\n- 版本定位摘要\n- 新增功能\n- 优化改进\n- Bug 修复\n'}},
  {kind:'mcp',id:'mcp:notes',name:'notes',description:'演示笔记服务',source:'https://example.com/mcp',transport:'streamable_http',managed:true,enabled:true,config:{url:'https://example.com/mcp',headers:{},env:{},enabled:true,startup_timeout_sec:20,tool_timeout_sec:60}},
];
const overrides:Record<string,Record<string,boolean>>={};
// Skill 正文档位：键不在就是跟随默认。
const residency:Record<string,Record<string,boolean>>={};
const memberAccess:Record<string,Record<string,boolean>>={};
const memberAudience:Record<string,Record<string,{min_role?:string;users:string[];groups:string[]}>>={};
const hiddenPresets=new Set<string>();
// demoMCPPresets 复刻 model/agent/mcp_presets.go 的内置清单，只留界面要用的字段。
const demoMCPPresets=[{
 id:'gitea',name:'gitea',title:'Gitea',
 summary:'接入自建或公有 Gitea 的仓库、Issue 与 Pull Request。需要先自行安装官方 gitea-mcp，再填实例地址和访问令牌。',
 docs_url:'https://gitea.com/gitea/gitea-mcp',
 transports:[
  {id:'stdio',label:'本机拉起 gitea-mcp',hint:'推荐：先从 gitea.com/gitea/gitea-mcp 的 Releases 下载对应平台的二进制，放进 PATH 或 Diana 主程序旁边。Diana 在本机拉起它，令牌只存在这条 MCP 的环境变量里，不经过第三方。',verifiable:true,fields:[
   {key:'host',label:'Gitea 实例地址',placeholder:'https://git.example.com',required:true},
   {key:'token',label:'访问令牌',hint:'Gitea 里生成的个人访问令牌，按 MCP 环境变量存放，不回显。',required:true,secret:true},
   {key:'command',label:'可执行文件',placeholder:'留空按 PATH 和主程序旁边查找',hint:'gitea-mcp 不在 PATH 里、也没放在主程序旁边时才填，可填命令名或绝对路径。'}
  ]},
  {id:'http',label:'连接已经跑起来的 gitea-mcp',hint:'已经用官方 Docker 镜像或别的机器跑了一份 gitea-mcp（-t http）时填它的地址。令牌配在那一侧，Diana 不经手。',fields:[
   {key:'url',label:'gitea-mcp 服务地址',placeholder:'http://127.0.0.1:8080/mcp',required:true},
   {key:'authorization',label:'Authorization 请求头',placeholder:'留空表示不带',hint:'只有给 gitea-mcp 另加了鉴权时才需要填。',secret:true}
  ]}
 ]
},{
 id:'mcdonalds',name:'mcdonalds',title:'麦当劳中国',
 summary:'麦当劳中国官方 MCP：查门店、菜单与营养信息，领麦麦省优惠券、积分兑换，以及麦乐送、到店取餐、得来速、团餐点单。令牌等同于点单权限，能直接下单付款。',
 docs_url:'https://github.com/M-China/mcd-mcp-server',
 transports:[
  {id:'http',label:'官方远程服务',hint:'麦当劳中国托管，不用自己跑任何东西，贴上令牌就能用。仅面向中国大陆（不含港澳台），每个令牌每分钟最多 600 次请求。',verifiable:true,fields:[
   {key:'token',label:'访问令牌',hint:'在 open.mcd.cn/mcp 用手机号登录后于控制台激活。这个令牌等同于你的点单权限，能直接下单付款，所以这条服务默认只有主人能用——放开给群成员等于让别人用你的账号点餐。',required:true,secret:true},
   {key:'url',label:'服务地址',placeholder:'https://mcp.mcd.cn',hint:'官方地址已经填好，除非官方改了地址，否则不用动。'}
  ]}
 ]
},{
 id:'luckin',name:'luckin',title:'瑞幸咖啡',
 summary:'瑞幸官方 MCP：查附近门店和商品、预览价格、一句话点单与再来一单。令牌等同于点单权限，能直接下单付款。',
 docs_url:'https://open.lkcoffee.com',
 transports:[
  {id:'http',label:'官方远程服务',hint:'瑞幸托管，不用自己跑任何东西，贴上令牌就能用。',verifiable:true,fields:[
   {key:'token',label:'访问令牌',hint:'用日常点单的手机号登录 open.lkcoffee.com 自助获取。这个令牌等同于你的点单权限，能直接下单付款，所以这条服务默认只有主人能用——放开给群成员等于让别人用你的账号点单。',required:true,secret:true},
   {key:'url',label:'服务地址',placeholder:'https://gwmcp.lkcoffee.com/order/user/mcp',hint:'官方地址已经填好，除非官方改了地址，否则不用动。'}
  ]}
 ]
}];

export function extensionDemoResponse(method:string,profile:string,body:Record<string,any>,profileIDs:string[]=[]){
 const operation=method==='GET'?'list':body.operation;
 if(operation==='list')return {items:entries.map(({content,files,config,...item})=>({...item,enabled:item.kind==='mcp'?(overrides[profile]?.[item.id]??item.enabled):item.enabled&&(overrides[profile]?.[item.id]??true),...(!profile&&item.kind==='skill'&&profileIDs.length?{enabled_profiles:profileIDs.filter(id=>item.enabled&&(overrides[id]?.[item.id]??true)).length,profile_count:profileIDs.length}:{}),...(profile?{members_enabled:memberAccess[profile]?.[item.id]??false,...(residency[profile]?.[item.id]!==undefined?{resident:residency[profile][item.id]}:{}),...(memberAudience[profile]?.[item.id]?{member_audience:memberAudience[profile][item.id]}:{})}:{})}))};
 if(operation==='residency'){
  const item=entries.find(i=>i.kind===body.kind&&i.name===body.name);if(!item)throw Error('扩展不存在');
  const values=residency[profile||body.profile_id]??={};
  if(typeof body.resident==='boolean')values[item.id]=body.resident;else delete values[item.id];
  return {ok:true};
 }
 // 预设清单和真实部署保持一致：演示里也能走一遍「选预设 → 填字段 → 添加」。
 if(operation==='presets')return {items:demoMCPPresets.map(preset=>({preset,installed:entries.some(i=>i.kind==='mcp'&&i.name===preset.name),hidden:hiddenPresets.has(preset.id)}))};
 // 「删掉」预设只是把那一行藏起来，随时能放回来。
 if(operation==='presets'&&body.action==='hide'){hiddenPresets.add(String(body.preset));return {ok:true}}
 if(operation==='presets'&&body.action==='show'){hiddenPresets.delete(String(body.preset));return {ok:true}}
 if(operation==='save'&&body.preset){
  const preset=demoMCPPresets.find(p=>p.id===body.preset);if(!preset)throw Error('预设不存在');
  const transport=preset.transports.find(t=>t.id===body.transport);if(!transport)throw Error('预设没有这种接法');
  for(const field of transport.fields)if(field.required&&!String(body.values?.[field.key]??'').trim())throw Error(`请填写「${field.label}」`);
  const name=body.name||preset.name;if(entries.some(i=>i.kind==='mcp'&&i.name===name))throw Error('名称已存在');
  const url=String(body.values?.url??'');
  // 配置照真实后端的样子拼一份，不然演示站里点开编辑是一张空表。
  const endpoint=url||String(transport.fields.find(f=>f.key==='url')?.placeholder??'');
  const config=body.transport==='stdio'
   ?{command:String(body.values?.command||'/app/gitea-mcp'),args:['-t','stdio'],env:{GITEA_HOST:String(body.values?.host??''),GITEA_ACCESS_TOKEN:''},enabled:true,startup_timeout_sec:20,tool_timeout_sec:60}
   :{url:endpoint,headers:body.values?.token?{Authorization:''}:{},enabled:true,startup_timeout_sec:20,tool_timeout_sec:60};
  entries.push({kind:'mcp',id:`mcp:${name}`,name,description:preset.summary,source:url||'managed',managed:true,enabled:true,config,preset:preset.id,preset_transport:body.transport,preset_values:Object.fromEntries(transport.fields.filter(f=>!f.secret).map(f=>[f.key,String(body.values?.[f.key]??'')])),transport:body.transport==='stdio'?'stdio':'streamable_http'});
  return {ok:true};
 }
 // 演示站不连任何外部服务，也就没法真的验令牌——照实说，不伪造一个「验过了」。
 if(operation==='verify')return {verified:false,supported:false,message:'演示模式不连接外部服务，无法检测令牌，请在真实部署中检测'};
 const item=entries.find(i=>i.kind===body.kind&&i.name===body.name);
 if(operation==='read'){
  if(!item)throw Error('扩展不存在');
  if(item.kind==='skill'){
   if(body.path){
    const text=item.files?.[String(body.path)];
    if(text===undefined)throw Error(`文件 ${body.path} 不存在`);
    return {path:String(body.path),size:text.length,editable:true,content:text};
   }
   const filePaths=Object.keys(item.files||{}).sort();
   return {content:item.content,managed:item.managed,bundled:filePaths.length>0,files:filePaths,file_entries:filePaths.map(p=>({path:p,size:(item.files?.[p]||'').length,editable:true}))};
  }
  return {config:item.config,configured_headers:Object.keys(item.config?.headers||{}),configured_env:Object.keys(item.config?.env||{}),...(item.preset?{preset:item.preset,preset_transport:item.preset_transport,preset_values:item.preset_values}:{})};
 }
 if(operation==='reveal'){if(!item)throw Error('扩展不存在');return {url:item.config?.url||'',headers:item.config?.headers||{},env:item.config?.env||{},preset_values:item.preset_values||{},preset_secrets:{}}}
 if(operation==='test')throw Error('演示模式不连接外部 MCP，请在真实部署中测试');
 if(operation==='enabled'&&item?.kind==='mcp'&&!body.profile_id){item.enabled=body.enabled;for(const values of Object.values(overrides))delete values[item.id];return {ok:true}}
 if(operation==='enabled'&&item?.kind==='skill'&&!body.profile_id){if(!profileIDs.length)throw Error('还没有机器人');for(const id of profileIDs)(overrides[id]??={})[item.id]=body.enabled;return {ok:true}}
 if(operation==='enabled'){if(!item||!body.profile_id)throw Error('请选择机器人');(overrides[body.profile_id]??={})[item.id]=body.enabled;return {ok:true}}
 if(operation==='members'){if(!item)throw Error('扩展不存在');if(!body.profile_id)throw Error('请选择机器人');(memberAccess[body.profile_id]??={})[item.id]=body.enabled;return {ok:true}}
 if(operation==='audience'){if(!item)throw Error('扩展不存在');if(!body.profile_id)throw Error('请选择机器人');const users=(body.audience?.users||[]).filter(Boolean),groups=(body.audience?.groups||[]).filter(Boolean);const minRole=body.audience?.min_role||'';if(minRole&&minRole!=='admin')throw Error('身份门槛只支持 admin');const store=(memberAudience[body.profile_id]??={});if(users.length||groups.length||minRole)store[item.id]={...(minRole?{min_role:minRole}:{}),users,groups};else delete store[item.id];return {ok:true}}
 if(operation==='delete'){if(!item?.managed)throw Error('只读扩展不能删除');entries.splice(entries.indexOf(item),1);return {ok:true}}
 if(operation==='save'){
  if(body.source_url)throw Error('演示模式请直接导入 SKILL.md 或本地 ZIP 压缩包');
  if(body.kind==='skill'){
   if(body.archive_base64){
    const name=body.name||'uploaded-skill';
    if(item&&!item.managed)throw Error('只读扩展不能编辑');if(item&&!body.replace)throw Error('名称已存在');
    const next={kind:'skill' as const,id:`skill:${name}`,name,description:'从本地 ZIP 导入的演示技能包',source:'upload:zip',managed:true,enabled:true,bundled:true,content:`---\nname: ${name}\ndescription: 从本地 ZIP 导入的演示技能包\n---\n使用 \`run_skill_script\` 执行打包脚本。`,files:{'scripts/main.py':'#!/usr/bin/env python3\nprint("ok from zip")\n'}};
    if(item)Object.assign(item,next);else entries.push(next);
    return {ok:true};
   }
   const name=body.name||body.content?.match(/^name:\s*(.+)$/m)?.[1];if(!name)throw Error('请填写名称');
   if(item&&!item.managed)throw Error('只读扩展不能编辑');if(item&&!body.replace)throw Error('名称已存在');
   const mergedFiles:Record<string,string>={...(item?.files||{})};
   for(const del of (body.delete_files||[]))delete mergedFiles[String(del)];
   for(const [rel,val] of Object.entries(body.files||{}))mergedFiles[rel]=String(val);
   const next={kind:'skill' as const,id:`skill:${name}`,name,description:body.content?.match(/^description:\s*(.+)$/m)?.[1]||'',source:item?.source||'managed',managed:true,enabled:item?.enabled??true,bundled:Object.keys(mergedFiles).length>0,content:body.content,files:mergedFiles};
   if(item)Object.assign(item,next);else entries.push(next);
   return {ok:true};
  }
  const name=body.name;if(!name)throw Error('请填写名称');
  if(item&&!item.managed)throw Error('只读扩展不能编辑');if(item&&!body.replace)throw Error('名称已存在');
  const normalizedTransport=body.config?.command?'stdio':body.config?.transport==='sse'?'sse':'streamable_http';
  const next={kind:body.kind,id:`${body.kind}:${name}`,name,description:'',source:body.config?.url||(body.config?.command?String(body.config.command).split(/[\\/]/).pop():'managed'),managed:true,enabled:body.config?.enabled!==false,config:body.config,transport:normalizedTransport};
  if(item)Object.assign(item,next);else entries.push(next);return {ok:true};
 }
 throw Error('不支持的操作');
}
