-- A visual controller for one synthetic window. Only pixels and input receipts
-- are visible. No absolute target position or device-side state is passed in.
local x, y, xs, ys, count, lit = nil, nil, 0, 0, 0, 0
for row, pixels in ipairs(input.observation.samples) do
    for col, p in ipairs(pixels) do
        if p == 255 then x,y = col,row end
        if p == 204 then xs,ys,count = xs+col,ys+row,count+1 end
        if p == 158 then lit = lit+1 end
    end
end
if not input.observation.focused then return {summary="no focus"} end
if input.intent.watch then return {summary=lit>=24 and "visible selection" or "observing"} end
if input.intent.exercise then
    return {keys={"w","d"},move={dx=-2,dy=2},duration_ms=95,summary="moving"}
end
if lit>=24 then return {summary="selected",done=input.intent.finish==true} end
-- A successful click receipt is not proof the control changed. Do not repeat
-- the click unless the host has given us a genuinely new layout or intention.
if input.state.clicked then return {state=input.state,summary="awaiting confirmation"} end
if not x or count<60 or count>63 then return {summary="ambiguous"} end
local function delta(c) return math.max(-8,math.min(8,math.floor(c+0.5))) end
local dx,dy=delta(xs/count-x),delta(ys/count-y)
if dx==0 and dy==0 then
    return {click="left",duration_ms=20,state={clicked=true},summary="checking"}
end
return {move={dx=dx,dy=dy},duration_ms=20,summary="approaching"}
