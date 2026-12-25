'use strict';

// Hosted installers already contain the relay URL. Private relays need an
// explicit override, including when accessed via localhost.
function installCommand(os){
  const base=location.origin.replaceAll("'","%27");
  const embedded=document.documentElement.dataset.hosted==='1' && /^https:\/\/[a-z0-9.-]+(:[0-9]+)?$/i.test(base);
  if(os==='win')return embedded?
    'irm '+base+'/i | iex':
    "$env:RH_RELAY='"+base+"'; irm '"+base+"/i' | iex";
  return embedded?
    'curl -fsSL '+base+'/i.sh | sh':
    "curl -fsSL '"+base+"/i.sh' | RH_RELAY='"+base+"' sh";
}
