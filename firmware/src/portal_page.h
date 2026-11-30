// The phone setup page. Self-contained: no external fonts, scripts or images.
#pragma once

static const char PORTAL_PAGE[] PROGMEM = R"HTML(<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Frame setup</title>
<style>
:root{--fg:#1d1d1f;--muted:#6e6e73;--line:#d2d2d7;--bg:#fff;--accent:#0a66c2;--ok:#1a7f37;--bad:#c62828}
@media (prefers-color-scheme:dark){:root{--fg:#f5f5f7;--muted:#a1a1a6;--line:#3a3a3c;--bg:#111;--accent:#4c9dff;--ok:#3fb950;--bad:#ff6b6b}}
*{box-sizing:border-box}
body{margin:0;padding:20px 16px 40px;font:17px/1.4 -apple-system,system-ui,sans-serif;color:var(--fg);background:var(--bg);max-width:480px;margin-inline:auto}
h1{font-size:22px;margin:0 0 4px}
p{margin:0 0 14px;color:var(--muted);font-size:15px}
.row{display:flex;justify-content:space-between;align-items:center;margin:18px 0 6px}
.row b{font-size:15px}
#list button{display:flex;width:100%;justify-content:space-between;align-items:center;padding:12px 4px;border:0;border-bottom:1px solid var(--line);background:none;color:var(--fg);font:inherit;text-align:left}
#list button.sel{color:var(--accent);font-weight:600}
#list .sig{color:var(--muted);font-size:14px;white-space:nowrap;margin-left:10px}
#list .empty{color:var(--muted);padding:12px 4px;font-size:15px}
label{display:block;font-size:15px;margin:16px 0 6px}
input[type=text],input[type=password]{width:100%;padding:12px;font:inherit;border:1px solid var(--line);border-radius:8px;background:var(--bg);color:var(--fg)}
.show{display:flex;gap:8px;align-items:center;margin:8px 0 0;font-size:15px;color:var(--muted)}
button.main{width:100%;margin-top:20px;padding:14px;font:inherit;font-weight:600;border:0;border-radius:8px;background:var(--accent);color:#fff}
button.main:disabled{opacity:.5}
button.link{border:0;background:none;color:var(--accent);font:inherit;font-size:15px;padding:4px}
#msg{margin-top:16px;font-size:16px;min-height:1.4em}
#msg.ok{color:var(--ok)}#msg.bad{color:var(--bad)}
</style></head><body>
<h1>Connect the frame to Wi-Fi</h1>
<p>Choose your network and enter its password. The frame works with 2.4&nbsp;GHz Wi-Fi only, so 5&nbsp;GHz networks are not listed.</p>
<div class="row"><b>Networks</b><button class="link" id="refresh">Refresh</button></div>
<div id="list"><div class="empty">Looking for networks…</div></div>
<label for="ssid">Network name (type it if your network is hidden)</label>
<input type="text" id="ssid" autocapitalize="none" autocorrect="off" spellcheck="false" maxlength="32">
<label for="pass">Password</label>
<input type="password" id="pass" autocapitalize="none" autocorrect="off" spellcheck="false" maxlength="63">
<div class="show"><input type="checkbox" id="showpw"><span>Show password</span></div>
<div id="namebox" style="display:none">
<label for="fname">Frame name (for example: Γονείς)</label>
<input type="text" id="fname" maxlength="40" autocorrect="off" spellcheck="false">
<label for="femail">Your email (required): a welcome note, and reminders when the battery is low or the frame is offline</label>
<input type="email" id="femail" maxlength="100" autocapitalize="none" autocorrect="off" spellcheck="false" placeholder="name@example.com" required>
</div>
<button class="main" id="go">Connect</button>
<div id="msg"></div>
<script>
const $=id=>document.getElementById(id);
let busy=false;
function bars(r){return r>-55?'▂▄▆█':r>-67?'▂▄▆':r>-78?'▂▄':'▂'}
function esc(s){return s.replace(/[&<>"]/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;'}[c]))}
function render(nets){
  const l=$('list');
  if(!nets.length){l.innerHTML='<div class="empty">No 2.4 GHz networks found. Tap Refresh, or type the name below.</div>';return}
  l.innerHTML=nets.map((n,i)=>`<button data-i="${i}"><span>${esc(n.ssid)}</span><span class="sig">${n.secure?'🔒 ':''}${bars(n.rssi)}</span></button>`).join('');
  l.querySelectorAll('button').forEach(b=>b.onclick=()=>{
    l.querySelectorAll('button').forEach(x=>x.classList.remove('sel'));b.classList.add('sel');
    const n=nets[b.dataset.i];$('ssid').value=n.ssid;if(n.secure)$('pass').focus();else $('pass').value='';
  });
}
async function scan(refresh){
  $('refresh').disabled=true;
  if(refresh)$('list').innerHTML='<div class="empty">Looking for networks…</div>';
  for(let i=0;i<20;i++){
    try{const r=await fetch('/scan'+(refresh&&i==0?'?refresh=1':''));const j=await r.json();
      if(j.ask_name&&$('namebox').style.display=='none'){$('namebox').style.display='block';if(!$('fname').value)$('fname').value=j.name||'';if(!$('femail').value)$('femail').value=j.email||''}
      if(!j.scanning){render(j.networks);break}}catch(e){}
    await new Promise(r=>setTimeout(r,1000));
  }
  $('refresh').disabled=false;
}
function say(t,c){const m=$('msg');m.textContent=t;m.className=c||''}
async function connect(){
  const ssid=$('ssid').value.trim(),pass=$('pass').value;
  if(!ssid){say('Choose a network first.','bad');return}
  if(pass.length&&pass.length<8){say('Wi-Fi passwords are at least 8 characters.','bad');return}
  const em=$('femail').value.trim();
  if($('namebox').style.display!='none'&&!em){say('Enter your email address: the frame sends its reminders there.','bad');$('femail').focus();return}
  if(em&&!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(em)){say('That email address does not look right.','bad');return}
  busy=true;$('go').disabled=true;say('Connecting to '+ssid+'…');
  try{const r=await fetch('/connect',{method:'POST',headers:{'Content-Type':'application/x-www-form-urlencoded'},
      body:'ssid='+encodeURIComponent(ssid)+'&pass='+encodeURIComponent(pass)+'&name='+encodeURIComponent($('fname').value.trim())+'&email='+encodeURIComponent(em)});
    const j=await r.json();if(!j.ok){say(j.message,'bad');done();return}
    if(j.moving)say('Connecting to '+ssid+'… Your phone may drop off the setup network for a moment. If this page stops updating, look at the frame: it shows Connected when it is done.');}
  catch(e){say('Lost the frame. Make sure the phone is still on the Frame-Setup network.','bad');done();return}
  for(let i=0;i<90;i++){
    await new Promise(r=>setTimeout(r,1000));
    try{const j=await (await fetch('/status')).json();
      if(j.state=='ok'){say('Connected to '+j.ssid+'. The frame will now show it on its screen. You can close this page.','ok');$('go').disabled=true;return}
      if(j.state=='fail'){say(j.message,'bad');done();return}}catch(e){}
  }
  say('No answer from the frame. If its screen says Connected, you are done. Otherwise try again.','bad');done();
}
function done(){busy=false;$('go').disabled=false}
$('go').onclick=connect;
$('refresh').onclick=()=>{if(!busy)scan(true)};
$('showpw').onchange=e=>$('pass').type=e.target.checked?'text':'password';
$('pass').addEventListener('keydown',e=>{if(e.key=='Enter')connect()});
scan(false);
</script></body></html>)HTML";
