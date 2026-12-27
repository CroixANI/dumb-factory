  var key="dumb-factory.theme",root=document.documentElement,system=window.matchMedia("(prefers-color-scheme: light)");
  function storedTheme(){
    try{return localStorage.getItem(key);}catch(err){return null;}
  }
  function storeTheme(theme){
    try{localStorage.setItem(key,theme);}catch(err){return;}
  }
  function otherTheme(){
    var theme=root.getAttribute("data-theme")||(system.matches?"light":"dark");
    return theme==="light"?"dark":"light";
  }
  function labelThemeSwitch(){
    var button=document.getElementById("theme-switch"),action="Switch to "+otherTheme()+" theme";
    button.title=action;
    button.setAttribute("aria-label",action);
  }
  var stored=storedTheme();
  if(stored==="light"||stored==="dark"){root.setAttribute("data-theme",stored);}
  document.addEventListener("DOMContentLoaded",function(){
    labelThemeSwitch();
    system.addEventListener("change",labelThemeSwitch);
    document.getElementById("theme-switch").addEventListener("click",function(){
      var theme=otherTheme();
      root.setAttribute("data-theme",theme);
      labelThemeSwitch();
      storeTheme(theme);
    });
  });
