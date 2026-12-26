  function clockText(date,reference){
    var time={hour:"2-digit",minute:"2-digit"};
    if(date.toDateString()===reference.toDateString()){return date.toLocaleTimeString([],time);}
    return date.toLocaleString([],{month:"short",day:"numeric",hour:"2-digit",minute:"2-digit"});
  }
  function localize(root){
    var ts=root.querySelectorAll("time[datetime]");
    for(var i=0;i<ts.length;i++){
      var t=ts[i],d=new Date(t.getAttribute("datetime")),reference=t.getAttribute("data-clock");
      if(isNaN(d.getTime())){continue;}
      if(reference===null){
        t.title=t.textContent;
        t.textContent=d.toLocaleString();
      }else{
        t.textContent=clockText(d,new Date(reference));
      }
    }
  }
  localize(document);
