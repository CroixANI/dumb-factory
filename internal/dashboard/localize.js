  function localize(root){
    var ts=root.querySelectorAll("time[datetime]");
    for(var i=0;i<ts.length;i++){
      var t=ts[i],d=new Date(t.getAttribute("datetime"));
      if(!isNaN(d.getTime())){t.title=t.textContent;t.textContent=d.toLocaleString();}
    }
  }
  localize(document);
