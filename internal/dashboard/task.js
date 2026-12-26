  function taskHash(){
    var hash=window.location.hash,prefix="#task=";
    if(hash.indexOf(prefix)!==0){return "";}
    try{return decodeURIComponent(hash.slice(prefix.length));}catch(malformed){return "";}
  }
  function applyTask(view,cycle){
    var panel=view.querySelector("#task-view");
    if(!panel){return null;}
    var pages=panel.querySelectorAll("[data-task-page]"),shown=null;
    for(var i=0;i<pages.length;i++){
      var match=cycle!==""&&pages[i].getAttribute("data-task-page")===cycle;
      pages[i].hidden=!match;
      if(match){shown=pages[i];}
    }
    var missing=panel.querySelector("#task-missing");
    if(missing){
      missing.hidden=cycle===""||shown!==null;
      var id=missing.querySelector("[data-task-missing-id]");
      if(id){id.textContent=shown||cycle===""?"":cycle;}
    }
    panel.hidden=cycle==="";
    return shown?shown.querySelector(".task-page-title"):missing;
  }
