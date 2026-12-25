// node demo/test_scanlib.js  — exercises the page-detection / flatten engine in static/index.html
const fs=require('fs');const html=fs.readFileSync(__dirname+'/../static/index.html','utf8');
const src=html.slice(html.indexOf('/* SCANLIB-START'),html.indexOf('/* SCANLIB-END */'));
const Scan=new Function(src+';return Scan')();
let fails=0;const ok=(c,m)=>{console.log((c?'PASS ':'FAIL ')+m);if(!c)fails++};

function flatPage(W=600,H=849){const d=new Uint8ClampedArray(W*H*4).fill(236);for(let i=3;i<d.length;i+=4)d[i]=255;
  const bar=(x,y,w,h,v=30)=>{for(let j=y;j<y+h;j++)for(let i=x;i<x+w;i++){const o=(j*W+i)*4;d[o]=d[o+1]=d[o+2]=v}};
  bar(60,70,300,26);let y=140;for(let k=0;y<H-90;k++,y+=24)bar(60,y,W-120-((k*53)%140),7);
  return{data:d,width:W,height:H}}
function inv3(m){const[a,b,c,d,e,f,g,h,i]=m,A=e*i-f*h,B=-(d*i-f*g),C=d*h-e*g,det=a*A+b*B+c*C;
  return[A,-(b*i-c*h),b*f-c*e,B,a*i-c*g,-(a*f-c*d),C,-(a*h-b*g),a*e-b*d].map(v=>v/det)}
// photograph the flat page: place it on a dark desk at quad q (pixel coords)
function photo(w,h,q,{bg=[45,38,34],bright=1,blur=0}={}){
  const F=flatPage(),c=Scan.homography(F.width,F.height,q),M=inv3([c[0],c[1],c[2],c[3],c[4],c[5],c[6],c[7],1]);
  let d=new Uint8ClampedArray(w*h*4);
  for(let y=0;y<h;y++)for(let x=0;x<w;x++){const o=(y*w+x)*4,den=M[6]*x+M[7]*y+M[8],u=(M[0]*x+M[1]*y+M[2])/den,v=(M[3]*x+M[4]*y+M[5])/den;
    if(u>=0&&v>=0&&u<F.width-1&&v<F.height-1){const i=((v|0)*F.width+(u|0))*4;d[o]=F.data[i]*bright;d[o+1]=F.data[i+1]*bright;d[o+2]=F.data[i+2]*bright}
    else{d[o]=bg[0]+((x*7+y*3)%9);d[o+1]=bg[1];d[o+2]=bg[2]}d[o+3]=255}
  let img={data:d,width:w,height:h};
  for(let r=0;r<blur;r++){const g=new Uint8ClampedArray(d.length);for(let y=1;y<h-1;y++)for(let x=1;x<w-1;x++)for(let k=0;k<3;k++){let s=0;for(let dy=-1;dy<=1;dy++)for(let dx=-1;dx<=1;dx++)s+=img.data[((y+dy)*w+x+dx)*4+k];g[(y*w+x)*4+k]=s/9}
    for(let i=3;i<g.length;i+=4)g[i]=255;img={data:g,width:w,height:h}}
  return img}
const tilted=[[34,22],[168,30],[160,222],[26,206]];            // 200x240 frame, page fully inside, rotated + perspective
const a=Scan.analyse(photo(200,240,tilted));
ok(a.found&&a.ok,'tilted page found and fully in frame ('+a.reason+', area '+a.area.toFixed(2)+', fill '+a.fill.toFixed(2)+', aspect '+a.aspect.toFixed(2)+')');
const err=Math.max(...a.quad.map((p,i)=>Math.hypot(p[0]*200-tilted[i][0],p[1]*240-tilted[i][1])));
ok(err<5,'corner error '+err.toFixed(1)+'px of 200px frame');
ok(Scan.analyse(photo(200,240,[[-30,20],[170,24],[166,230],[-24,214]])).reason==='cut','page running off the frame edge -> "cut"');
{const card=(cx,cy,w,t)=>{const h=w/1.585,c=Math.cos(t),s=Math.sin(t);return[[-1,-1],[1,-1],[1,1],[-1,1]].map(([i,j])=>[cx+i*w/2*c-j*h/2*s,cy+i*w/2*s+j*h/2*c])};
  const q=card(120,210,205,.04),r=Scan.analyse(photo(240,427,q));
  ok(r.ok&&Math.max(...r.quad.map((p,i)=>Math.hypot(p[0]*240-q[i][0],p[1]*427-q[i][1])))<5,'driving licence held sideways in an upright frame is captured');
  ok(Scan.analyse(photo(240,427,card(120,210,140,.04))).reason==='far','driving licence too far away -> "far"')}
ok(Scan.analyse(photo(200,240,[[70,80],[130,82],[128,150],[72,148]])).reason==='far','small page -> "far"');
ok(Scan.analyse(photo(200,240,[[2,2],[198,3],[197,238],[3,237]])).reason==='near','page filling the frame -> "near"');
{const d=new Uint8ClampedArray(200*240*4);for(let i=0;i<d.length;i+=4){d[i]=d[i+1]=d[i+2]=40+(i/4)%7;d[i+3]=255}
 ok(Scan.analyse({data:d,width:200,height:240}).reason==='nopage','empty desk -> "nopage"')}
for(const[name,bg]of[['dark',[60,48,42]],['brown',[107,74,48]],['light',[170,125,85]]])for(const down of[true,false]){   // the grain has long straight lines, but no page
  const w=240,h=427,d=new Uint8ClampedArray(w*h*4);for(let y=0;y<h;y++)for(let x=0;x<w;x++){const u=down?x:y,z=1+.05*Math.sin(u*2.3)+.05*Math.sin(u*.71)+(u%90<2?-.3:0),o=(y*w+x)*4;for(let k=0;k<3;k++)d[o+k]=bg[k]*z;d[o+3]=255}
  const r=Scan.analyse({data:d,width:w,height:h});ok(r.reason==='nopage',`empty ${name} wooden desk, grain ${down?'up and down':'across'} -> "nopage" (${r.reason})`)}
for(const bg of[[107,74,48],[170,125,85],[214,205,186]]){const r=Scan.analyse(photo(240,427,[[-14,20],[254,22],[252,402],[-12,400]],{bg}));ok(r.reason==='near','page too wide for the screen -> "near" ('+r.reason+')')}
// hard scenes: shadow across the page, pale desks, a printed table that must not be mistaken for the page
function shade(im,f){for(let y=0;y<im.height;y++)for(let x=0;x<im.width;x++){const o=(y*im.width+x)*4,k=f(x/im.width,y/im.height);for(let c=0;c<3;c++)im.data[o+c]*=k}return im}
const upright=[[30,60],[212,66],[208,330],[26,322]],worst=(r,q,w,h)=>r.found?Math.max(...r.quad.map((p,i)=>Math.hypot(p[0]*w-q[i][0],p[1]*h-q[i][1]))):99;
const phoneShadow=(x,y)=>.6+.4/(1+Math.exp((x-.2-y*.45)/.02));
for(const[name,bg,f]of[['shadow across the page, beige desk',[196,184,160],phoneShadow],['shadow across the page, dark desk',[60,48,42],phoneShadow],['cream desk',[214,205,186],()=>1],['pale grey desk',[216,216,216],()=>1],['pale grey desk with shadow',[216,216,216],phoneShadow]]){
  const r=Scan.analyse(shade(photo(240,426,upright,{bg,blur:1}),f)),e=worst(r,upright,240,426);ok(r.ok&&e<4,name+': page found, corners within '+e.toFixed(1)+'px ('+r.reason+')')}
{const im=photo(240,426,upright,{bg:[236,236,236],blur:0});   // no visible page edge at all: must refuse, never crop to the print
 for(const[x0,y0,x1,y1]of[[50,190,190,270]])for(let y=y0;y<=y1;y++)for(let x=x0;x<=x1;x++)if(y===y0||y===y1||x===x0||x===x1){const o=(y*240+x)*4;im.data[o]=im.data[o+1]=im.data[o+2]=60}
 const r=Scan.analyse(im);ok(!r.ok,'invisible page edge with a printed table -> not captured ('+r.reason+')')}
// flatten: take a bigger photo with the same geometry, detect on a small copy, warp, compare with the flat original
const S=3,bigQ=tilted.map(p=>[p[0]*S,p[1]*S]),big=photo(600,720,bigQ);
const sz=Scan.outSize(bigQ);ok(Math.abs(sz.h/sz.w-Scan.A4)<0.03,'output is A4 proportion '+sz.w+'x'+sz.h);
const flat=Scan.warp(big,a.quad.map(p=>[p[0]*600,p[1]*720]),sz.w,sz.h),F=flatPage();
function cells(im,nx,ny){const o=[];for(let cy=0;cy<ny;cy++)for(let cx=0;cx<nx;cx++){let s=0,n=0;const x0=Math.floor(cx*im.width/nx),x1=Math.floor((cx+1)*im.width/nx),y0=Math.floor(cy*im.height/ny),y1=Math.floor((cy+1)*im.height/ny);
  for(let y=y0;y<y1;y++)for(let x=x0;x<x1;x++){s+=im.data[(y*im.width+x)*4]; n++}o.push(s/n)}return o}
const c1=cells(flat,20,28),c2=cells(F,20,28),mae=c1.reduce((s,v,i)=>s+Math.abs(v-c2[i]),0)/c1.length;
ok(mae<12,'flattened page matches the real flat page (mean cell error '+mae.toFixed(1)+'/255)');
const corners=[0,19,c1.length-20,c1.length-1].map(i=>c1[i]);ok(corners.every(v=>v>200),'no desk left in the corners ('+corners.map(v=>v|0)+')');
// readability
function crop(im){return im}
const good=Scan.quality(Scan.warp(photo(600,720,bigQ),bigQ,600,849)),soft=Scan.quality(Scan.warp(photo(600,720,bigQ,{blur:3}),bigQ,600,849)),dim=Scan.quality(Scan.warp(photo(600,720,bigQ,{bright:.32}),bigQ,600,849));
console.log('  sharpness good/soft:',good.sharp.toFixed(2),soft.sharp.toFixed(2),' mean good/dim:',good.mean.toFixed(0),dim.mean.toFixed(0));
ok(!good.blurry&&!good.dark&&!good.flat,'sharp, bright page reads as readable');
ok(soft.blurry,'blurred page flagged');ok(dim.dark,'dark page flagged');
{const im=Scan.warp(photo(600,720,bigQ,{bright:.7}),bigQ,600,849);   // a short letter: a few lines, the rest white space
 for(let y=230;y<849;y++)for(let x=0;x<600;x++){const o=(y*600+x)*4;im.data[o]=im.data[o+1]=im.data[o+2]=165}
 const s=Scan.quality(im);ok(!s.blurry&&!s.dark&&!s.flat,'short letter, mostly white space, reads as readable')}
process.exit(fails?1:0);
