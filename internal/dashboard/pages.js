  var sectionNames=["now","history","usage"];
  var currentPage={name:"now",cycle:""},pagePositions=Object.create(null),openedLink=null,lastScroll={left:window.scrollX,top:window.scrollY};
  function pageAddress(){
    return new URLSearchParams(window.location.hash.slice(1));
  }
  function readPage(){
    var cycle=taskHash();
    if(cycle!==""){return {name:"task",cycle:cycle};}
    var name=pageAddress().get("view");
    if(name==="releases"){name="history";}
    return {name:sectionNames.indexOf(name)<0?"now":name,cycle:""};
  }
  function openedFrom(){
    var state=window.history.state;
    return state&&sectionNames.indexOf(state.from)>=0?state.from:"";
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
  function markSection(){
    var selected=currentPage.name==="task"?openedFrom():currentPage.name,links=document.querySelectorAll("#sections [data-section]");
    for(var i=0;i<links.length;i++){
      if(links[i].getAttribute("data-section")===selected){
        links[i].setAttribute("aria-current","page");
      }else{
        links[i].removeAttribute("aria-current");
      }
    }
  }
  function applyPage(root){
    var view=root.id==="view"?root:root.querySelector("#view");
    if(!view){return null;}
    var target=applyTask(view,currentPage.cycle),pages=view.querySelectorAll("[data-page]");
    for(var i=0;i<pages.length;i++){
      var shown=pages[i].getAttribute("data-page")===currentPage.name;
      pages[i].hidden=!shown;
      if(shown){target=pages[i].querySelector(".page-title");}
    }
    var backs=view.querySelectorAll("[data-back]"),opener=openedFrom()||"now";
    for(var j=0;j<backs.length;j++){
      backs[j].textContent=backs[j].getAttribute("data-to-"+opener);
      backs[j].setAttribute("href","#view="+opener);
    }
    return target;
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
    if(opened&&currentPage.name==="task"){rememberOpener(before.name);}
    if(currentPage.name==="history"){
      if(!opened||window.location.hash!=="#view=history"){readHistory();}
      applyHistory(document);
    }
    var target=applyPage(document);
    markSection();
    if(before.name===currentPage.name&&before.cycle===currentPage.cycle){return;}
    if(currentPage.name==="task"){
      revealRails(document.getElementById("task-view"));
    }else{
      revealResetRails(document.querySelector('[data-page="'+currentPage.name+'"]'));
    }
    var saved=currentPage.name==="task"?null:pagePositions[currentPage.name];
    window.scrollTo(saved?saved.left:0,saved?saved.top:0);
    focusFirst([opened||!saved?null:pageLink(saved.origin),target]);
  }
  document.addEventListener("click",function(event){
    var control=event.target&&event.target.closest?event.target.closest("[data-task-link],[data-page-link],[data-back]"):null;
    if(!control||event.button!==0||event.metaKey||event.ctrlKey||event.shiftKey||event.altKey){return;}
    if(control.hasAttribute("data-back")){
      if(openedFrom()!==""){
        event.preventDefault();
        window.history.back();
      }
      return;
    }
    if(control.getAttribute("data-section")===currentPage.name){
      event.preventDefault();
      return;
    }
    pagePositions[currentPage.name]={origin:linkOrigin(control),left:window.scrollX,top:window.scrollY};
    openedLink={hash:control.hash};
  });
  window.addEventListener("scroll",function(){
    lastScroll={left:window.scrollX,top:window.scrollY};
  });
  window.addEventListener("popstate",function(){
    if(openedLink===null){pagePositions[currentPage.name]={origin:"",left:lastScroll.left,top:lastScroll.top};}
  });
  window.addEventListener("hashchange",showPage);
  currentPage=readPage();
  if(currentPage.name==="history"){readHistory();}
  applyHistory(document);
  var openedPage=applyPage(document);
  markSection();
  if(currentPage.name==="task"){
    revealRails(document.getElementById("task-view"));
  }else{
    revealResetRails(document.querySelector('[data-page="'+currentPage.name+'"]'));
  }
  if(currentPage.name!=="now"){focusFirst([openedPage]);}
