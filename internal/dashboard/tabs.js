  function applyTabs(root,group,selected){
    var tabs=root.querySelectorAll("[data-"+group+"-tab]"),panels=root.querySelectorAll("[data-"+group+"-panel]"),known=false;
    for(var i=0;i<tabs.length;i++){
      if(tabs[i].getAttribute("data-"+group+"-tab")===selected){known=true;}
    }
    if(!known){return;}
    for(var j=0;j<tabs.length;j++){
      var current=tabs[j].getAttribute("data-"+group+"-tab")===selected;
      tabs[j].setAttribute("aria-selected",String(current));
      tabs[j].tabIndex=current?0:-1;
    }
    for(var k=0;k<panels.length;k++){
      panels[k].hidden=panels[k].getAttribute("data-"+group+"-panel")!==selected;
    }
  }
  function nextTab(key,at,count){
    if(key==="ArrowRight"){return (at+1)%count;}
    if(key==="ArrowLeft"){return (at+count-1)%count;}
    if(key==="Home"){return 0;}
    if(key==="End"){return count-1;}
    return -1;
  }
  function listenTabs(group,select){
    var attribute="data-"+group+"-tab";
    function eventTab(event){
      return event.target&&event.target.closest?event.target.closest("["+attribute+"]"):null;
    }
    document.addEventListener("click",function(event){
      var tab=eventTab(event);
      if(tab){select(tab.getAttribute(attribute));}
    });
    document.addEventListener("keydown",function(event){
      var tab=eventTab(event);
      if(!tab||event.metaKey||event.ctrlKey||event.shiftKey||event.altKey){return;}
      var tabs=Array.prototype.slice.call(tab.parentNode.querySelectorAll("["+attribute+"]")),next=nextTab(event.key,tabs.indexOf(tab),tabs.length);
      if(next<0){return;}
      event.preventDefault();
      select(tabs[next].getAttribute(attribute));
      tabs[next].focus();
    });
  }
