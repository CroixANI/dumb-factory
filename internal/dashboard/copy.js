  var copyStates=Object.create(null);
  function copyKey(button){
    var owner=button.closest("[data-key]");
    return owner?owner.getAttribute("data-key"):"";
  }
  function copyButton(key){
    var buttons=document.querySelectorAll("[data-copy]");
    for(var i=0;i<buttons.length;i++){
      if(copyKey(buttons[i])===key){return buttons[i];}
    }
    return null;
  }
  function copySource(button){
    return button.parentNode.querySelector("[data-copy-source]");
  }
  function showCopyState(button){
    var state=copyStates[copyKey(button)],source=copySource(button);
    button.textContent=state==="copied"?"Copied":"Copy path";
    button.toggleAttribute("data-copied",state==="copied");
    source.toggleAttribute("data-open",state==="manual");
    source.textContent=state==="manual"?source.title:source.getAttribute("data-copy-source");
  }
  function applyCopies(root){
    var buttons=root.querySelectorAll("[data-copy]");
    for(var i=0;i<buttons.length;i++){showCopyState(buttons[i]);}
  }
  function selectPath(button){
    var selection=window.getSelection(),range=document.createRange();
    range.selectNodeContents(copySource(button));
    selection.removeAllRanges();
    selection.addRange(range);
  }
  function selectedPath(){
    var selection=window.getSelection(),node=selection&&selection.rangeCount>0&&!selection.isCollapsed?selection.anchorNode:null;
    var element=node&&node.nodeType===Node.TEXT_NODE?node.parentNode:node;
    var source=element&&element.closest?element.closest("[data-copy-source]"):null;
    return source?copyKey(source):"";
  }
  function keepSelectedPath(key){
    var button=key===""?null:copyButton(key);
    if(button){selectPath(button);}
  }
  function copyWithCommand(text){
    var area=document.createElement("textarea"),focused=document.activeElement,copied=false;
    area.value=text;
    area.readOnly=true;
    area.className="copy-buffer";
    document.body.appendChild(area);
    area.focus({preventScroll:true});
    area.select();
    area.setSelectionRange(0,text.length);
    try{copied=document.execCommand("copy");}catch(refused){copied=false;}
    area.remove();
    if(focused&&typeof focused.focus==="function"){focused.focus({preventScroll:true});}
    return copied;
  }
  function finishCopy(key,copied){
    copyStates[key]=copied?"copied":"manual";
    var button=copyButton(key);
    if(!button){return;}
    showCopyState(button);
    button.parentNode.querySelector("[data-copy-status]").textContent=copied?"Path copied":"Copying failed. The full path is selected, copy it manually.";
    if(!copied){selectPath(button);}
  }
  function copyPath(button){
    var key=copyKey(button),text=copySource(button).title;
    function fallback(){finishCopy(key,copyWithCommand(text));}
    if(!navigator.clipboard||!navigator.clipboard.writeText){
      fallback();
      return;
    }
    navigator.clipboard.writeText(text).then(function(){finishCopy(key,true);},fallback);
  }
  function endCopied(event){
    var button=event.target&&event.target.closest?event.target.closest("[data-copied]"):null;
    if(!button){return;}
    delete copyStates[copyKey(button)];
    showCopyState(button);
    button.parentNode.querySelector("[data-copy-status]").textContent="";
  }
  document.addEventListener("click",function(event){
    var button=event.target&&event.target.closest?event.target.closest("[data-copy]"):null;
    if(button){copyPath(button);}
  });
  document.addEventListener("animationend",endCopied);
  document.addEventListener("animationcancel",endCopied);
