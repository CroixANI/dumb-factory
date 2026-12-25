  var usageView={tab:"provider"};
  function applyUsage(root){
    var tabs=root.querySelectorAll("[data-usage-tab]"),panels=root.querySelectorAll("[data-usage-panel]"),known=false;
    for(var i=0;i<tabs.length;i++){
      if(tabs[i].getAttribute("data-usage-tab")===usageView.tab){known=true;}
    }
    if(!known){return;}
    for(var j=0;j<tabs.length;j++){
      var selected=tabs[j].getAttribute("data-usage-tab")===usageView.tab;
      tabs[j].setAttribute("aria-selected",String(selected));
      tabs[j].tabIndex=selected?0:-1;
    }
    for(var k=0;k<panels.length;k++){
      panels[k].hidden=panels[k].getAttribute("data-usage-panel")!==usageView.tab;
    }
  }
  function usageTab(event){
    var tab=event.target&&event.target.closest?event.target.closest("[data-usage-tab]"):null;
    return tab&&tab.closest("#usage")?tab:null;
  }
  function selectUsage(tab){
    usageView.tab=tab.getAttribute("data-usage-tab");
    applyUsage(document);
  }
  document.addEventListener("click",function(event){
    var tab=usageTab(event);
    if(tab){selectUsage(tab);}
  });
  document.addEventListener("keydown",function(event){
    var tab=usageTab(event);
    if(!tab){return;}
    var tabs=Array.prototype.slice.call(tab.parentNode.querySelectorAll("[data-usage-tab]")),at=tabs.indexOf(tab),next=-1;
    if(event.key==="ArrowRight"){next=(at+1)%tabs.length;}
    else if(event.key==="ArrowLeft"){next=(at+tabs.length-1)%tabs.length;}
    else if(event.key==="Home"){next=0;}
    else if(event.key==="End"){next=tabs.length-1;}
    if(next<0){return;}
    event.preventDefault();
    selectUsage(tabs[next]);
    tabs[next].focus();
  });
  applyUsage(document);
