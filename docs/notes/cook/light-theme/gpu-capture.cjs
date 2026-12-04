// Hardware-browser temporal capture. Invoke on hueb after shared-preview adapter failure.
// Source travels through git; dependencies and output stay outside the checkout.
const fs=require('node:fs');
const path=require('node:path');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright-core');
const args=process.argv.slice(2), arg=(name,def)=>{const i=args.indexOf(name);return i<0?def:args[i+1]};
const url=arg('--url','http://localhost:18899/?demo=1');
const out=arg('--out','/tmp/devbox-light-gpu-output');
const width=+arg('--width','1440'),height=+arg('--height','1000');
const renderer=arg('--renderer','webgpu'),reduced=args.includes('--reduced'),routes=args.includes('--routes');
(async()=>{
 fs.mkdirSync(path.join(out,'frames'),{recursive:true});
 const browser=await chromium.launch({executablePath:process.env.CHROME_PATH||'/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',headless:true,args:['--enable-unsafe-webgpu','--use-angle=metal']});
 try {
 const context=await browser.newContext({viewport:{width,height},deviceScaleFactor:1,reducedMotion:reduced?'reduce':'no-preference'});
 const p=await context.newPage(),errors=[];p.on('pageerror',e=>errors.push(e.message));
 const u=new URL(url);u.searchParams.set('renderer',renderer);u.searchParams.set('atmos',renderer);await p.goto(u.href,{waitUntil:'load'});
 await p.waitForFunction(()=>document.documentElement.dataset.renderer&&document.documentElement.dataset.renderer!=='none');
 await p.waitForFunction(()=>document.querySelector('#atmos.on'));
 await p.waitForTimeout(1800);
 await p.emulateMedia({reducedMotion:'reduce'});await p.waitForTimeout(180);
 const reducedBefore=await p.evaluate(()=>window.__dbxAtmos);await p.waitForTimeout(250);
 const reducedAfter=await p.evaluate(()=>window.__dbxAtmos);
 if(reducedAfter.running||reducedAfter.frames!==reducedBefore.frames)throw new Error('Reduced motion did not stop atmosphere');
 await p.emulateMedia({reducedMotion:'no-preference'});await p.waitForTimeout(400);
 const resumed=await p.evaluate(()=>window.__dbxAtmos);
 if(!resumed.running||resumed.frames<=reducedAfter.frames)throw new Error('Atmosphere failed to resume after reduced motion');
 if(reduced){await p.emulateMedia({reducedMotion:'reduce'});await p.waitForTimeout(180);}
 const preferenceTransitions={reducedBefore,reducedAfter,resumed};
 const provenance=await p.evaluate(async()=>{const a=await navigator.gpu?.requestAdapter();return {url:location.href,backend:document.documentElement.dataset.renderer,ambient:document.documentElement.dataset.atmos||null,atmosInfo:window.__dbxAtmos||null,adapter:a?{info:a.info?{vendor:a.info.vendor,architecture:a.info.architecture,device:a.info.device,description:a.info.description}:null,isFallbackAdapter:a.isFallbackAdapter}:null,reduced:matchMedia('(prefers-reduced-motion: reduce)').matches,width:innerWidth,height:innerHeight,scrollWidth:document.documentElement.scrollWidth,canvases:[...document.querySelectorAll('canvas')].map(c=>{const r=c.getBoundingClientRect();return {id:c.id,width:c.width,height:c.height,rect:{x:r.x,y:r.y,width:r.width,height:r.height}}})}});
 if(provenance.backend!==renderer)throw new Error('Requested '+renderer+' but got '+provenance.backend);
 if(renderer==='webgpu'&&(!provenance.adapter||provenance.ambient!=='webgpu'))throw new Error('WebGPU adapter/atmosphere absent');
 if(provenance.scrollWidth>width)throw new Error('Horizontal overflow');
 if(renderer==='webgpu'&&!reduced){const data=await p.evaluate(()=>window.dbxAtmos.capture());if(data)fs.writeFileSync(path.join(out,'atmos-before.png'),Buffer.from(data.split(',')[1],'base64'));}
 const frames=[],start=Date.now(); let phase='stationary', lastFrame=0;
 const cdp=await context.newCDPSession(p);
 cdp.on('Page.screencastFrame',async e=>{
  await cdp.send('Page.screencastFrameAck',{sessionId:e.sessionId}).catch(()=>{});
  if(Date.now()-lastFrame<110)return;lastFrame=Date.now();
  const index=frames.length;
  fs.writeFileSync(path.join(out,'frames',`frame-${String(index).padStart(4,'0')}.png`),Buffer.from(e.data,'base64'));
  frames.push({index,seconds:(Date.now()-start)/1000,phase,metadata:e.metadata});
 });
 await cdp.send('Page.startScreencast',{format:'png',maxWidth:width,maxHeight:height,everyNthFrame:1});
 for(let i=0;i<80;i++){
  phase=i<20?'stationary':i<30?'pointer':i<40?'scroll-down':i<50?'scroll-up':i<65?'menu':'closed';
  if(i===19&&renderer==='webgpu'&&!reduced){const data=await p.evaluate(()=>window.dbxAtmos.capture());if(data)fs.writeFileSync(path.join(out,'atmos-after.png'),Buffer.from(data.split(',')[1],'base64'));}
  if(i>=20&&i<30)await p.mouse.move(width*.15+(i-20)*width*.065,height*.42,{steps:2});
  if(routes&&[30,40,44,48].includes(i)){const route={30:'setup',40:'shares',44:'log',48:'front'}[i];phase='route-'+route;await p.locator('[data-nav="'+route+'"]').click();}
  if(!routes&&(i===30||i===34))await p.mouse.wheel(0,Math.min(height*.55,450));
  if(!routes&&(i===40||i===44))await p.mouse.wheel(0,-Math.min(height*.55,450));
  if(i===50){await p.evaluate(()=>window.scrollTo(0,0));await p.locator('#tourBtn').click();}
  if(i===65)await p.keyboard.press('Escape');
  await p.waitForTimeout(140);
 }
 await cdp.send('Page.stopScreencast');
 const finalState=await p.evaluate(()=>({atmos:window.__dbxAtmos,hero:window.__dbxStats}));
 fs.writeFileSync(path.join(out,'manifest.json'),JSON.stringify({provenance,preferenceTransitions,finalState,errors,frames},null,2));
 if(renderer==='webgpu'&&finalState.atmos.gpuFrames<1)throw new Error('No completed WebGPU atmosphere submissions');
 if(errors.length)throw new Error(errors.join('\n'));
 console.log(JSON.stringify({out,provenance,frameCount:frames.length,duration:frames.at(-1)?.seconds,errors}));
 await context.close();
 } finally {await browser.close();}
})().catch(e=>{console.error(e);process.exitCode=1});
