  var historyView={filter:"all",dir:""};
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
  function applyHistory(root){
    var list=root.querySelector("#history-list");
    if(!list){return;}
    var entries=Array.prototype.slice.call(list.querySelectorAll("details[data-group]")),shown=0;
    entries.sort(compareHistory);
    for(var i=0;i<entries.length;i++){
      var visible=historyView.filter==="all"||entries[i].getAttribute("data-group")===historyView.filter;
      entries[i].hidden=!visible;
      if(visible){shown++;}
      list.appendChild(entries[i]);
    }
    var empty=root.querySelector("#history-empty");
    if(empty){empty.hidden=shown>0;}
    var filters=root.querySelectorAll("[data-filter]");
    for(var j=0;j<filters.length;j++){
      filters[j].setAttribute("aria-pressed",String(filters[j].getAttribute("data-filter")===historyView.filter));
    }
    var sort=root.querySelector("[data-sort]");
    if(sort){sort.setAttribute("data-dir",historyView.dir);}
    var order=root.querySelector("#history-order");
    if(order){order.textContent=order.getAttribute("data-order-"+(historyView.dir||"none"));}
  }
  document.addEventListener("click",function(event){
    var control=event.target&&event.target.closest?event.target.closest("[data-filter],[data-sort]"):null;
    if(!control||!control.closest("#history")){return;}
    if(control.hasAttribute("data-filter")){
      historyView.filter=control.getAttribute("data-filter");
    }else{
      historyView.dir=historyView.dir==="desc"?"asc":"desc";
    }
    applyHistory(document);
  });
  applyHistory(document);
