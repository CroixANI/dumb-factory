  var usageView={tab:"provider",metric:"cost"};
  function applyTrend(root){
    var buttons=root.querySelectorAll("[data-trend-metric]"),panels=root.querySelectorAll("[data-trend-panel]");
    for(var i=0;i<buttons.length;i++){
      buttons[i].setAttribute("aria-pressed",String(buttons[i].getAttribute("data-trend-metric")===usageView.metric));
    }
    for(var j=0;j<panels.length;j++){
      panels[j].hidden=panels[j].getAttribute("data-trend-panel")!==usageView.metric;
    }
  }
  function applyUsage(root){
    applyTabs(root,"usage",usageView.tab);
    applyTrend(root);
  }
  listenTabs("usage",function(tab){
    usageView.tab=tab;
    applyUsage(document);
  });
  document.addEventListener("click",function(event){
    var button=event.target&&event.target.closest?event.target.closest("[data-trend-metric]"):null;
    if(button){
      usageView.metric=button.getAttribute("data-trend-metric");
      applyUsage(document);
    }
  });
  applyUsage(document);
