  var taskView={cycle:"",origin:"",left:0,top:0,pushed:false};
  function taskHash(){
    var hash=window.location.hash,prefix="#task=";
    if(hash.indexOf(prefix)!==0){return "";}
    try{return decodeURIComponent(hash.slice(prefix.length));}catch(malformed){return "";}
  }
  function applyTask(root){
    var view=root.id==="view"?root:root.querySelector("#view");
    var panel=view?view.querySelector("#task-view"):null;
    if(!panel){return null;}
    var cycle=taskView.cycle,pages=panel.querySelectorAll("[data-task-page]"),shown=null;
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
    view.setAttribute("data-view",cycle===""?"dashboard":"task");
    return shown?shown.querySelector(".task-page-title"):missing;
  }
  function taskLink(origin){
    var links=document.querySelectorAll("[data-task-link]");
    for(var i=0;i<links.length;i++){
      if(links[i].getAttribute("data-task-link")===origin){return links[i];}
    }
    return null;
  }
  function showTask(){
    var before=taskView.cycle;
    taskView.cycle=taskHash();
    var target=applyTask(document);
    if(taskView.cycle!==""){
      revealRails(document.getElementById("task-view"));
      window.scrollTo(0,0);
      if(target&&typeof target.focus==="function"){target.focus({preventScroll:true});}
      return;
    }
    taskView.pushed=false;
    if(before===""){return;}
    window.scrollTo(taskView.left,taskView.top);
    var link=taskLink(taskView.origin);
    if(link){link.focus({preventScroll:true});}
  }
  document.addEventListener("click",function(event){
    var control=event.target&&event.target.closest?event.target.closest("[data-task-link],[data-task-back]"):null;
    if(!control||event.button!==0||event.metaKey||event.ctrlKey||event.shiftKey||event.altKey){return;}
    if(control.hasAttribute("data-task-back")){
      event.preventDefault();
      if(taskView.pushed){window.history.back();}else{window.location.hash="";}
      return;
    }
    if(taskView.cycle===""){
      taskView.origin=control.getAttribute("data-task-link");
      taskView.left=window.scrollX;
      taskView.top=window.scrollY;
    }
    taskView.pushed=true;
  });
  window.addEventListener("hashchange",showTask);
  taskView.cycle=taskHash();
  var opened=applyTask(document);
  if(taskView.cycle!==""){revealRails(document.getElementById("task-view"));}
  if(taskView.cycle!==""&&opened&&typeof opened.focus==="function"){opened.focus({preventScroll:true});}
