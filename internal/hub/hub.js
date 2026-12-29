  localize(document);
  function selectedFilter(){
    var match=/^#filter=(active|attention|stopped)$/.exec(window.location.hash);
    return match?match[1]:"all";
  }
  function applyFilter(root){
    var filter=selectedFilter(),buttons=root.querySelectorAll("[data-filter]"),rows=root.querySelectorAll("[data-filters]"),empty=root.querySelector("#no-match"),shown=0;
    for(var i=0;i<buttons.length;i++){
      buttons[i].setAttribute("aria-pressed",String(buttons[i].getAttribute("data-filter")===filter));
    }
    for(var j=0;j<rows.length;j++){
      var matches=rows[j].getAttribute("data-filters").split(" ").indexOf(filter)>=0;
      rows[j].hidden=!matches;
      if(matches){shown++;}
    }
    if(empty){empty.hidden=shown>0;}
  }
  document.addEventListener("click",function(event){
    var button=event.target.closest("[data-filter]");
    if(!button){return;}
    var filter=button.getAttribute("data-filter");
    window.history.replaceState(null,"",filter==="all"?window.location.pathname+window.location.search:"#filter="+filter);
    applyFilter(document);
  });
  window.addEventListener("hashchange",function(){applyFilter(document);});
  applyFilter(document);
  var narrow=window.matchMedia("(max-width:700px)"),folded=false,opened={};
  function rememberFolds(){
    if(!folded){return;}
    var folds=document.querySelectorAll("[data-fold]");
    for(var i=0;i<folds.length;i++){opened[folds[i].getAttribute("data-fold")]=folds[i].open;}
  }
  function applyFolds(root){
    var folds=root.querySelectorAll("[data-fold]");
    folded=narrow.matches;
    for(var i=0;i<folds.length;i++){
      folds[i].open=!folded||opened[folds[i].getAttribute("data-fold")]===true||folds[i].contains(document.activeElement);
    }
  }
  function hashTarget(){
    var id=window.location.hash.slice(1);
    try{return document.getElementById(id)||document.getElementById(decodeURIComponent(id));}catch(err){return null;}
  }
  function revealTarget(){
    var target=hashTarget(),fold=target?target.closest("[data-fold]"):null;
    if(!fold||fold.open){return;}
    fold.open=true;
    target.scrollIntoView();
  }
  document.addEventListener("click",function(event){
    if(!folded&&event.target.closest("[data-fold]>summary")){event.preventDefault();}
  });
  narrow.addEventListener("change",function(){
    rememberFolds();
    applyFolds(document);
  });
  window.addEventListener("hashchange",revealTarget);
  applyFolds(document);
  revealTarget();
  var live=document.body.dataset;
  if(!window.fetch||!window.DOMParser||!window.AbortController){return;}
  var lastGood=new Date(),reloading=false;
  function connection(lost){
    var badges=document.querySelectorAll("[data-mode]"),checks=document.querySelectorAll("[data-last-check]");
    for(var i=0;i<badges.length;i++){
      badges[i].hidden=(badges[i].getAttribute("data-mode")==="lost")!==lost;
    }
    for(var j=0;j<checks.length;j++){
      checks[j].textContent=lastGood.toLocaleTimeString();
    }
    document.getElementById("connection").hidden=!lost;
  }
  function swap(html){
    var next=new DOMParser().parseFromString(html,"text/html"),view=next.getElementById("view"),data=next.body.dataset;
    if(!view||!data.instanceId||!data.version||!data.assets){throw new Error("Invalid page");}
    if(data.assets!==live.assets){
      reloading=true;
      window.location.reload();
      return;
    }
    applyFilter(view);
    localize(view);
    rememberFolds();
    applyFolds(view);
    var current=document.getElementById("view"),focused=document.activeElement,left=window.scrollX,top=window.scrollY;
    var focusId=focused&&current.contains(focused)?focused.id:"";
    current.replaceWith(view);
    var target=focusId?document.getElementById(focusId):null;
    if(target){target.focus({preventScroll:true});}
    window.scrollTo(left,top);
    Object.assign(live,data);
  }
  function schedule(){
    var every=reloading?60000:parseInt(live.refresh,10);
    setTimeout(poll,every>0?every:5000);
  }
  async function poll(){
    var controller=new AbortController();
    var timeout=setTimeout(function(){controller.abort();},10000);
    var options={cache:"no-store",signal:controller.signal};
    try{
      var response=await fetch(live.status+window.location.search,options);
      if(!response.ok){throw new Error("HTTP "+response.status);}
      var status=await response.json();
      if(status.instance_id!==live.instanceId||String(status.version)!==live.version){
        var page=await fetch(live.page+window.location.search,options);
        if(!page.ok){throw new Error("HTTP "+page.status);}
        swap(await page.text());
      }
      lastGood=new Date();
      connection(false);
    }catch(err){
      controller.abort();
      connection(true);
    }finally{
      clearTimeout(timeout);
      schedule();
    }
  }
  connection(false);
  schedule();
