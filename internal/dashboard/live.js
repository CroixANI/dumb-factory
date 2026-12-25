  var live=document.body.dataset;
  if(!window.fetch||!window.DOMParser||!window.AbortController){return;}
  function pad(n){return n<10?"0"+n:""+n;}
  function tick(){
    var cs=document.querySelectorAll("[data-deadline]"),now=Date.now();
    for(var i=0;i<cs.length;i++){
      var d=Date.parse(cs[i].getAttribute("data-deadline"));
      if(isNaN(d)){continue;}
      var s=Math.ceil((d-now)/1000);
      if(s>0){
        var h=Math.floor(s/3600),m=Math.floor(s%3600/60);
        cs[i].textContent="in "+(h>0?h+"h"+pad(m)+"m":m+"m")+pad(s%60)+"s";
      }else{
        cs[i].textContent="due now; waiting for the factory to report recovery";
      }
    }
  }
  var conn=document.getElementById("conn");
  function status(text){if(conn){conn.textContent=text;}}
  function expandedKeys(root){
    var keys=Object.create(null),ds=root.querySelectorAll("details[data-key]");
    for(var i=0;i<ds.length;i++){
      if(ds[i].open){keys[ds[i].getAttribute("data-key")]=true;}
    }
    return keys;
  }
  function keepExpanded(next){
    var keys=expandedKeys(document.getElementById("view")),ds=next.querySelectorAll("details[data-key]");
    for(var i=0;i<ds.length;i++){
      if(keys[ds[i].getAttribute("data-key")]===true){ds[i].open=true;}
    }
  }
  function swap(html){
    var doc=new DOMParser().parseFromString(html,"text/html");
    var next=doc.getElementById("view"),heading=doc.querySelector("header h1"),data=doc.body.dataset;
    if(!next||!heading||!doc.title||!data.instanceId||data.repository===undefined||!data.version){
      throw new Error("Invalid dashboard");
    }
    keepExpanded(next);
    localize(next);
    document.getElementById("view").replaceWith(next);
    document.querySelector("header h1").textContent=heading.textContent;
    document.title=doc.title;
    Object.assign(live,data);
    tick();
  }
  function schedule(){
    var every=parseInt(live.refresh,10);
    setTimeout(poll,every>0?every:5000);
  }
  async function poll(){
    var controller=new AbortController();
    var timeout=setTimeout(function(){controller.abort();},10000);
    var options={cache:"no-store",signal:controller.signal};
    try{
      var response=await fetch("api/status",options);
      if(!response.ok){throw new Error("HTTP "+response.status);}
      var st=await response.json();
      if(st.instance_id!==live.instanceId||st.repository!==live.repository||String(st.version)!==live.version){
        var page=await fetch("./",options);
        if(!page.ok){throw new Error("HTTP "+page.status);}
        swap(await page.text());
      }
      status("Connected; last checked "+new Date().toLocaleTimeString()+".");
    }catch(err){
      controller.abort();
      status("Factory unreachable; showing the last received snapshot.");
    }finally{
      clearTimeout(timeout);
      schedule();
    }
  }
  tick();
  setInterval(tick,1000);
  schedule();
