Texture2D<float4> source : register(t0);
Texture2DMS<float4> multisampled : register(t1);

cbuffer Placement : register(b0) {
    uint2 origin;
    uint samples;
};

float4 ps_single(float4 pos : SV_Position) : SV_Target {
    return source.Load(int3(uint2(pos.xy) - origin, 0));
}

float4 ps_msaa(float4 pos : SV_Position) : SV_Target {
    uint2 pixel = uint2(pos.xy) - origin;
    float4 color = multisampled.Load(pixel, 0) + multisampled.Load(pixel, 1);
    if (samples == 4) {
        color += multisampled.Load(pixel, 2) + multisampled.Load(pixel, 3);
    }
    return round(color * (255.0 / samples)) / 255.0;
}
