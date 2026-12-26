  var historyView={tab:"tasks",filter:"all",dir:"",page:1};
  function readHistory(){
    var params=pageAddress(),dir=params.get("sort"),page=parseInt(params.get("page"),10);
    historyView.tab=params.get("view")==="releases"||params.get("tab")==="releases"?"releases":"tasks";
    historyView.filter=params.get("status")||"all";
    historyView.dir=dir==="asc"||dir==="desc"?dir:"";
    historyView.page=page>0?page:1;
  }
  function writeHistory(){
    if(readPage().name!=="history"){return;}
    var hash="#view=history";
    if(historyView.tab!=="tasks"){hash+="&tab="+historyView.tab;}
    if(historyView.page>1){hash+="&page="+historyView.page;}
    if(historyView.filter!=="all"){hash+="&status="+encodeURIComponent(historyView.filter);}
    if(historyView.dir){hash+="&sort="+historyView.dir;}
    if(hash===window.location.hash){return;}
    try{window.history.replaceState(window.history.state,"",hash);}catch(err){return;}
  }
  function historyNumber(entry,name){
    var n=parseInt(entry.getAttribute(name),10);
    return isNaN(n)?0:n;
  }
  function compareHistory(a,b){
    if(historyView.dir){
      var x=historyNumber(a,"data-start-rank"),y=historyNumber(b,"data-start-rank");
      if(x!==y){
        if(!x){return 1;}
        if(!y){return -1;}
        return historyView.dir==="asc"?x-y:y-x;
      }
    }
    return historyNumber(a,"data-order")-historyNumber(b,"data-order");
  }
  function applyHistoryFilter(root){
    var filters=root.querySelectorAll("[data-filter]"),known=false;
    for(var i=0;i<filters.length;i++){
      if(filters[i].getAttribute("data-filter")===historyView.filter){known=true;}
    }
    if(!known){historyView.filter="all";}
    for(var j=0;j<filters.length;j++){
      filters[j].setAttribute("aria-pressed",String(filters[j].getAttribute("data-filter")===historyView.filter));
    }
  }
  function applyHistoryPager(root,total,size,pages){
    var pager=root.querySelector("#history-pager");
    if(!pager){return;}
    pager.hidden=total===0;
    if(total===0){
      pager.querySelector("#history-position").textContent="";
      return;
    }
    var first=(historyView.page-1)*size+1,last=Math.min(total,historyView.page*size);
    pager.querySelector("#history-position").textContent="Page "+historyView.page+" of "+pages+" · "+(first===last?"task "+first:"tasks "+first+"–"+last)+" of "+total;
    pager.querySelector("#history-prev").setAttribute("aria-disabled",String(historyView.page<=1));
    pager.querySelector("#history-next").setAttribute("aria-disabled",String(historyView.page>=pages));
  }
  function applyHistoryList(root){
    var list=root.querySelector("#history-list");
    if(!list){return;}
    applyHistoryFilter(root);
    var entries=Array.prototype.slice.call(list.querySelectorAll("details[data-group]"));
    entries.sort(compareHistory);
    var matching=entries.filter(function(entry){
      return historyView.filter==="all"||entry.getAttribute("data-group")===historyView.filter;
    });
    var size=historyNumber(list,"data-page-size")||entries.length,pages=Math.max(1,Math.ceil(matching.length/size));
    historyView.page=Math.min(historyView.page,pages);
    var visible=matching.slice((historyView.page-1)*size,historyView.page*size);
    for(var i=0;i<entries.length;i++){
      entries[i].hidden=visible.indexOf(entries[i])<0;
      list.appendChild(entries[i]);
    }
    var empty=root.querySelector("#history-empty");
    if(empty){empty.hidden=matching.length>0;}
    applyHistoryPager(root,matching.length,size,pages);
    var sort=root.querySelector("[data-sort]");
    if(sort){sort.setAttribute("data-dir",historyView.dir);}
    var order=root.querySelector("#history-order");
    if(order){order.textContent=order.getAttribute("data-order-"+(historyView.dir||"none"));}
  }
  function applyHistory(root){
    applyTabs(root,"history",historyView.tab);
    applyHistoryList(root);
    writeHistory();
  }
  listenTabs("history",function(tab){
    historyView.tab=tab;
    applyHistory(document);
  });
  document.addEventListener("click",function(event){
    var control=event.target&&event.target.closest?event.target.closest("[data-filter],[data-sort],[data-history-step]"):null;
    if(!control||!control.closest("#history")||control.getAttribute("aria-disabled")==="true"){return;}
    if(control.hasAttribute("data-history-step")){
      historyView.page+=historyNumber(control,"data-history-step");
    }else{
      historyView.page=1;
      if(control.hasAttribute("data-filter")){
        historyView.filter=control.getAttribute("data-filter");
      }else{
        historyView.dir=historyView.dir==="desc"?"asc":"desc";
      }
    }
    applyHistory(document);
    var list=document.getElementById("history-list");
    if(list&&list.getBoundingClientRect().top<0){list.scrollIntoView();}
  });
