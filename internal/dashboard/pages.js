  var currentPage={name:"dashboard",cycle:""},pagePositions=Object.create(null),openedLink=null;
  function readPage(){
    var cycle=taskHash();
    if(cycle!==""){return {name:"task",cycle:cycle};}
    var name=new URLSearchParams(window.location.hash.slice(1)).get("view");
    return {name:name==="history"||name==="releases"?name:"dashboard",cycle:""};
  }
  function openedFrom(){
    var state=window.history.state;
    return state&&typeof state.from==="string"?state.from:"";
  }
  function rememberOpener(name){
    try{window.history.replaceState({from:name},"");}catch(err){return;}
  }
  function revealResetRails(root){
    var rails=root.querySelectorAll("[data-rail]");
    for(var i=0;i<rails.length;i++){
      if(rails[i].scrollLeft===0){revealRail(rails[i]);}
    }
  }
  function applyPage(root){
    var view=root.id==="view"?root:root.querySelector("#view");
    if(!view){return null;}
    var target=applyTask(view,currentPage.cycle),pages=view.querySelectorAll("[data-page]");
    for(var i=0;i<pages.length;i++){
      var shown=pages[i].getAttribute("data-page")===currentPage.name;
      pages[i].hidden=!shown;
      if(shown){target=pages[i].querySelector("h2");}
    }
    var back=view.querySelector("#task-back");
    if(back){back.textContent=back.getAttribute(openedFrom()==="history"?"data-to-history":"data-to-dashboard");}
    view.setAttribute("data-view",currentPage.name);
    return currentPage.name==="dashboard"?null:target;
  }
  function linkOrigin(link){
    return link.getAttribute("data-task-link")||link.getAttribute("data-page-link");
  }
  function pageLink(origin){
    var links=document.querySelectorAll("[data-task-link],[data-page-link]");
    for(var i=0;i<links.length;i++){
      if(linkOrigin(links[i])===origin){return links[i];}
    }
    return null;
  }
  function focusFirst(targets){
    for(var i=0;i<targets.length;i++){
      if(!targets[i]){continue;}
      targets[i].focus({preventScroll:true});
      if(document.activeElement===targets[i]){return;}
    }
  }
  function showPage(){
    var before=currentPage,opened=openedLink!==null&&openedLink.hash===window.location.hash;
    openedLink=null;
    currentPage=readPage();
    if(opened){rememberOpener(before.name);}
    if(currentPage.name==="history"){
      readHistory();
      applyHistory(document);
    }
    var target=applyPage(document);
    if(currentPage.name==="task"){
      revealRails(document.getElementById("task-view"));
    }else if(currentPage.name==="dashboard"&&before.name!=="dashboard"){
      revealResetRails(document.getElementById("view"));
    }
    if(before.name===currentPage.name&&before.cycle===currentPage.cycle){return;}
    var saved=opened||currentPage.name==="task"?null:pagePositions[currentPage.name];
    if(!saved){
      window.scrollTo(0,0);
      focusFirst([target]);
      return;
    }
    window.scrollTo(saved.left,saved.top);
    focusFirst([pageLink(saved.origin),target]);
  }
  document.addEventListener("click",function(event){
    var control=event.target&&event.target.closest?event.target.closest("[data-task-link],[data-page-link],[data-back]"):null;
    if(!control||event.button!==0||event.metaKey||event.ctrlKey||event.shiftKey||event.altKey){return;}
    if(control.hasAttribute("data-back")){
      event.preventDefault();
      if(openedFrom()!==""){window.history.back();}else{window.location.hash="";}
      return;
    }
    pagePositions[currentPage.name]={origin:linkOrigin(control),left:window.scrollX,top:window.scrollY};
    openedLink={hash:control.hash};
  });
  window.addEventListener("hashchange",showPage);
  currentPage=readPage();
  if(currentPage.name==="history"){readHistory();}
  applyHistory(document);
  var openedPage=applyPage(document);
  if(currentPage.name==="task"){revealRails(document.getElementById("task-view"));}
  focusFirst([openedPage]);
