  if(/\/r\/[^\/]+\/[^\/]+\/$/.test(window.location.pathname)){
    var hubLink=document.getElementById("hub-link");
    hubLink.hidden=false;
    hubLink.nextElementSibling.hidden=true;
  }
