-- Only an observation, a previously calibrated template set and a bounded intent.
-- A missing or ambiguous target may cancel following but cannot suppress a local dodge.
local intent, settings, pixels = input.intent, input.settings, input.observation.samples
if intent.pause then return {summary="paused"} end
local function near(a,b)
    return a and b and math.abs(a-b) <= settings.tolerance
end

-- Find three-stripe patches at arbitrary screen positions and integer zooms.
-- Indexing by the first band avoids a scan per candidate.
local library, found = {}, {}
for name, pattern in pairs(settings.templates) do
    found[name] = {}
    for luma = pattern[1]-settings.tolerance, pattern[1]+settings.tolerance do
        if not library[luma] then library[luma] = {} end
        table.insert(library[luma],name)
    end
end
for y,row in ipairs(pixels) do
    for x,value in ipairs(row) do
        if library[value] then
            for _,label in ipairs(library[value]) do
                local p = settings.templates[label]
                if not near(row[x-1],p[1]) then
                    for z=1,settings.max_zoom do
                        local matched = true
                        for j=0,3*z-1 do
                            if not near(row[x+j],p[1+math.floor(j/z)]) then
                                matched = false
                                break
                            end
                        end
                        if matched then
                            table.insert(found[label],{x=x,y=y,z=z})
                            break
                        end
                    end
                end
            end
        end
    end
end

local self = found[settings.player]
if #self ~= 1 then return {summary="player uncertain"} end
local me, prior = self[1], input.state
local pitch = me.z * settings.pitch
local function danger(x,y)
    local row = pixels[me.y+1+y*pitch]
    local pixel = row and row[me.x+x*pitch]
    return not pixel or near(pixel,settings.warning)
end
local unsafe = danger(0,0)
local targets = found[intent.target] or {}
local state = {}
local label = #targets > 1 and "ambiguous" or "lost"
if #targets == 1 and targets[1].z == me.z then
    local t = targets[1]
    -- Relative displacement in units of the observed glyph. No world coordinates.
    state.dx, state.dy = (t.x-me.x)/pitch, (t.y-me.y)/pitch
    state.stable = 1
    if prior.dx and math.abs(prior.dx-state.dx)+math.abs(prior.dy-state.dy) <= settings.max_jump then
        state.stable = prior.stable+1
    end
    label = state.stable >= settings.confirm and "locked" or "confirming"
end
local tracking = label == "locked"
if not tracking and not unsafe then return {summary=label,state=state} end

-- Eliminate unsafe actions before comparing their utility. A held position costs
-- nothing. One local step may only close the gap once the track is confirmed.
local function gap(dx,dy)
    return math.abs(state.dx-dx)+math.abs(state.dy-dy)
end
local best, score = nil, unsafe and -math.huge or 0
for _,move in ipairs(settings.directions) do
    local x,y,key = move[1],move[2],move[3]
    if not danger(x,y) then
        local gain = tracking and gap(0,0)-gap(x,y) or 0
        local value = gain * settings.progress - (prior.key == key and 0 or settings.turn_cost)
        if tracking and gap(x,y) < intent.standoff then value = value - settings.crowding end
        if value > score then best,score = key,value end
    end
end
local function propose(key,reason)
    state.key = key
    return {keys={key},duration_ms=settings.duration_ms,state=state,summary=reason}
end
if unsafe then
    if best then return propose(best,"evade") end
    return {summary="no safe exit",state=state}
end
if best then return propose(best,"follow:"..intent.target) end
if not intent.reserve and gap(0,0) <= settings.range then
    local ready, dark = #found[settings.ready], #found[settings.cooldown]
    if ready == 1 and dark == 0 then return propose(settings.skill,"use") end
    if dark == 1 and ready == 0 then return {state=state,summary="cooldown"} end
    return {state=state,summary="uncertain status"}
end
return {state=state,summary="hold:"..intent.target}
