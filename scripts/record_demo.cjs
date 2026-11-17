const { chromium } = require('C:/Users/korob/.cache/codex-runtimes/codex-primary-runtime/dependencies/node/node_modules/playwright');
const fs = require('fs');
(async()=>{
 const browser=await chromium.launch({executablePath:'C:/Program Files/Google/Chrome/Application/chrome.exe',headless:true});
 const context=await browser.newContext({viewport:{width:1920,height:1080},recordVideo:{dir:'delivery/video',size:{width:1920,height:1080}}});
 const page=await context.newPage();
 await page.goto('http://127.0.0.1:18050');
 for(let stage=0;stage<6;stage++){
  const response=await fetch('http://127.0.0.1:18050/stage/'+stage,{method:'POST'});
  if(!response.ok)throw new Error('stage '+stage);
  await page.waitForTimeout(3000);
  await page.screenshot({path:`delivery/video/stage-${stage}.png`});
  console.log('stage',stage);
  await page.waitForTimeout(30000);
 }
 const file=await page.video().path();
 await context.close();await browser.close();
 fs.writeFileSync('delivery/video/recording.json',JSON.stringify({file,width:1920,height:1080,stages:6,secondsPerStage:33},null,2));
})().catch(e=>{console.error(e);process.exit(1)});
