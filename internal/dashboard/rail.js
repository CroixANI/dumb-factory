  function railStage(rail){
    var focus=rail.getAttribute("data-focus"),stages=rail.querySelectorAll("[data-stage]");
    for(var i=0;i<stages.length;i++){
      if(stages[i].getAttribute("data-stage")===focus){return stages[i];}
    }
    return null;
  }
  function revealRail(rail){
    var stage=railStage(rail);
    if(!stage){return;}
    var left=stage.offsetLeft,right=left+stage.offsetWidth;
    if(left<rail.scrollLeft){
      rail.scrollLeft=left;
    }else if(right>rail.scrollLeft+rail.clientWidth){
      rail.scrollLeft=right-rail.clientWidth;
    }
  }
  function revealRails(root){
    var rails=root.querySelectorAll("[data-rail]");
    for(var i=0;i<rails.length;i++){revealRail(rails[i]);}
  }
  revealRails(document);
