package main

// The gate's pre-auth HTML pages (setup/login and the non-loopback setup
// refusal). Templates only — routing and auth logic stay in main.go.

const devHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Ennote</title>
<style>:root{--bg:#0d1117;--bg-secondary:#161b22;--border:#30363d;--text:#e6edf3;--text-dim:#8b949e;--accent:#58a6ff;}
*{box-sizing:border-box;margin:0;padding:0;}
body{background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;}
.welcome{text-align:center;max-width:480px;padding:40px;}
.welcome h1{font-size:24px;margin-bottom:12px;}
.welcome p{color:var(--text-dim);margin-bottom:24px;line-height:1.6;}
.welcome input{width:100%;background:var(--bg-secondary);border:1px solid var(--border);border-radius:6px;padding:10px 14px;color:var(--text);font-size:14px;margin-bottom:12px;outline:none}
.welcome input:focus{border-color:var(--accent)}
.welcome button{width:100%;background:var(--accent);border:none;border-radius:6px;padding:10px;color:#fff;font-size:14px;font-weight:600;cursor:pointer}
.welcome button:hover{filter:brightness(1.1)}
.error{color:#f85149;margin-top:8px;font-size:13px;display:none}
</style></head><body>
<div class="welcome"><h1>Ennote</h1><p>Auditable local agent runtime built around Agent Flow</p>
<div id="setup"><input id="pw" type="password" placeholder="Set a password (min 8 chars) to start"><button onclick="setup()">Set Password</button></div>
<div id="login" style="display:none"><input id="loginpw" type="password" placeholder="Password"><button onclick="login()">Login</button></div>
<div id="error" class="error"></div></div>
<script>
let needs="";
fetch("/api/auth/status").then(r=>r.json()).then(d=>{
  if(d.authenticated){document.body.innerHTML='<div style="text-align:center;padding:60px"><h1>Ennote</h1><p style="color:var(--text-dim)">Loading…</p></div>';window.location="/";return}
  if(d.requiresPassword){document.getElementById("setup").style.display="none";document.getElementById("login").style.display="block"}
});
function setup(){
  const pw=document.getElementById("pw").value;
  if(pw.length<8){showError("Minimum 8 characters");return}
  fetch("/api/auth/setup",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({password:pw})}).then(r=>r.json()).then(d=>{
    if(d.status==="password set"){document.getElementById("setup").style.display="none";document.getElementById("login").style.display="block"}
    else showError(d.error||"Failed")
  }).catch(e=>showError(e.message))
}
function login(){
  const pw=document.getElementById("loginpw").value;
  fetch("/api/auth/login",{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify({password:pw})}).then(r=>r.json()).then(d=>{
    if(d.status==="ok") window.location="/";
    else showError(d.error||"Wrong password")
  }).catch(e=>showError(e.message))
}
function showError(msg){const e=document.getElementById("error");e.textContent=msg;e.style.display="block"}
</script></body></html>`

const setupDeniedHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Ennote</title>
<style>:root{--bg:#0d1117;--text:#e6edf3;--text-dim:#8b949e;}
body{background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;margin:0}
.welcome{text-align:center;max-width:480px;padding:40px}
p{color:var(--text-dim);line-height:1.6}
</style></head><body>
<div class="welcome"><h1>Ennote</h1><p>Initial password setup must be completed from this machine (localhost). After that, LAN clients can log in.</p></div>
</body></html>`
