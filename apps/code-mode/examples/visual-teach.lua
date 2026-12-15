-- A reviewer labels two or more example patches per class. The raw frames are
-- short-lived; only the calibration (not sample positions) is needed at run time.
local tolerance = input.tolerance
assert(tolerance > 0 and tolerance <= 12)
local templates = {}
local function matches(a,b)
    for i=1,3 do
        if math.abs(a[i]-b[i]) > 2*tolerance then return false end
    end
    return true
end
for label, examples in pairs(input.labels) do
    local values = {{},{},{}}
    local seen, count = {}, 0
    for _,patch in ipairs(examples) do
        local row = input.frames[patch.frame][patch.y]
        local z = patch.scale or 1
        assert(not seen[patch.frame] and z >= 1 and z <= 3 and z == math.floor(z))
        seen[patch.frame],count = true,count+1
        for i=1,3 do
            for x=patch.x+(i-1)*z,patch.x+i*z-1 do
                assert(row[x] and row[x] >= 0 and row[x] <= 255)
                table.insert(values[i],row[x])
            end
        end
    end
    assert(count>=2,"need independent observations")
    local signature = {}
    for i,v in ipairs(values) do
        table.sort(v)
        assert(v[#v]-v[1] <= 2*tolerance,"inconsistent label")
        signature[i] = math.floor((v[1]+v[#v])/2+0.5)
    end
    assert(math.abs(signature[1]-signature[2])>2*tolerance,"low contrast")
    for _,other in pairs(templates) do
        assert(not matches(signature,other),"separate the two labels")
    end
    templates[label] = signature
end
return {templates=templates,tolerance=tolerance}
